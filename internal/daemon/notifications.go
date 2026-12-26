package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	maxNotifications = 100
	maxButtons       = 3
	maxLinkSize      = 1000
	maxStreams       = 16 // of one user and one kind
	// Forgetting all notifications at once must fit too.
	maxWaitingEvents = 2 * maxNotifications
)

var (
	errNobody                = &problem{"not_shown", "Nobody is using a desktop on this computer"}
	errNoProgram             = &problem{"not_shown", "No program that shows notifications is running for the user of this computer"}
	errNotificationsDisabled = &problem{"notifications_disabled", "Notifications from Home Assistant are disabled on this computer"}
	errOldPairing            = errors.New("the computer has been paired again or disconnected")
	errUnknown               = fail(http.StatusNotFound, "unknown_notification", "There is no such button that can still be answered")
	errNotSent               = fail(http.StatusServiceUnavailable, "not_connected", "There is no connection to Home Assistant")
	errManyStreams           = fail(http.StatusInternalServerError, "internal", "This user has too many open streams")

	notificationIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	linkPattern           = regexp.MustCompile("^[A-Za-z0-9\\-._~:/?#\\[\\]@!$&'()*+,;=%]+$")
)

type button struct {
	Action string  `json:"action"`
	Title  string  `json:"title"`
	Link   *string `json:"link"`
}

type notification struct {
	ID      string   `json:"id"`
	Title   *string  `json:"title"`
	Message string   `json:"message"`
	Link    *string  `json:"link"`
	Buttons []button `json:"buttons"`
	Urgency string   `json:"urgency"`

	tag *string
	// Guarded by d.mu.
	users     []string // who got it
	answering bool     // an answer is being sent
}

// event is one message to the programs that show notifications.
type event struct {
	text    string
	written chan<- struct{} // buffered, nil when nobody waits for it
}

// stream is a program that shows notifications to user.
type stream struct {
	user   string
	events chan event // closed when the program doesn't keep up
}

func newEvent(kind string, data any) event {
	text, _ := json.Marshal(data) // only strings, so it can't fail
	return event{text: "event: " + kind + "\ndata: " + string(text) + "\n\n"}
}

// parseNotification makes links complete with the address of Home Assistant.
func parseNotification(message map[string]json.RawMessage, address string) (*notification, error) {
	fields, err := field[map[string]json.RawMessage](message, "notification")
	if err != nil {
		return nil, err
	}
	n := &notification{Buttons: []button{}}
	var link *string
	var buttons []map[string]json.RawMessage
	var errs [6]error
	n.ID, errs[0] = field[string](fields, "id")
	n.Title, errs[1] = field[*string](fields, "title")
	n.Message, errs[2] = field[string](fields, "message")
	n.tag, errs[3] = field[*string](fields, "tag")
	link, errs[4] = field[*string](fields, "link")
	buttons, errs[5] = field[[]map[string]json.RawMessage](fields, "buttons")
	if err := cmp.Or(errs[:]...); err != nil {
		return nil, err
	}
	if !notificationIDPattern.MatchString(n.ID) || len(buttons) > maxButtons || (n.Message == "" && (n.Title == nil || *n.Title == "")) {
		return nil, protocolError("Notification with a wrong ID, too many buttons or no text")
	}
	n.Urgency, _ = field[string](fields, "urgency") // a wrong one must not stop the notification
	if n.Urgency != "low" && n.Urgency != "critical" {
		n.Urgency = "normal"
	}
	n.Link = completeLink(link, address)
	for _, fields := range buttons {
		var b button
		var errs [3]error
		b.Action, errs[0] = field[string](fields, "action")
		b.Title, errs[1] = field[string](fields, "title")
		link, errs[2] = field[*string](fields, "link")
		if err := cmp.Or(errs[:]...); err != nil {
			return nil, err
		}
		b.Link = completeLink(link, address)
		n.Buttons = append(n.Buttons, b)
	}
	return n, nil
}

// completeLink returns nil for a link that docs/protocol.md doesn't allow.
func completeLink(link *string, address string) *string {
	if link == nil || len(*link) > maxLinkSize || !linkPattern.MatchString(*link) {
		return nil
	}
	if strings.HasPrefix(*link, "/") {
		path := *link
		if end := strings.IndexAny(path, "?#"); end >= 0 {
			path = path[:end]
		}
		segments := strings.Split(strings.NewReplacer("%2e", ".", "%2E", ".").Replace(path), "/")
		if strings.HasPrefix(path, "//") || slices.Contains(segments, ".") || slices.Contains(segments, "..") {
			return nil
		}
		complete := address + *link
		return &complete
	}
	scheme, rest, ok := strings.Cut(*link, "://")
	scheme = strings.ToLower(scheme)
	if !ok || (scheme != "http" && scheme != "https") {
		return nil
	}
	// Only the host is parsed: the rest may have a "%" that isn't an escape.
	host := rest
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		host = rest[:end]
	}
	u, err := url.Parse(scheme + "://" + host)
	if err != nil || u.Hostname() == "" || strings.Contains(host, "@") {
		return nil
	}
	complete := scheme + "://" + rest
	return &complete
}

// checkCurrent is checkFresh for a change of the notifications. d.mu must be held, so that nothing
// from an old pairing is remembered after a new one.
func (s *session) checkCurrent() error {
	if s.d.run != s.run {
		return errOldPairing
	}
	return s.checkFresh()
}

func (s *session) showNotification(ctx context.Context, n *notification) error {
	s.d.mu.Lock()
	if !s.d.extra.AllowNotifications {
		err := s.checkCurrent()
		if err == nil {
			if n.tag != nil {
				s.d.forgetTag(*n.tag)
			}
			err = errNotificationsDisabled
		}
		s.d.mu.Unlock()
		return err
	}
	s.d.mu.Unlock()
	screens, err := s.d.system.screens(ctx)
	written, err := s.publishNotification(n, screens, err)
	if err != nil {
		return err
	}
	select {
	case <-written:
		return nil
	case <-time.After(s.d.timing.show):
	}
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	s.d.forget(func(other *notification) bool { return other == n })
	return errNoProgram
}

// publishNotification returns a channel that gets a value when a program has got the notification.
func (s *session) publishNotification(n *notification, screens []screen, screensErr error) (<-chan struct{}, error) {
	d := s.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := s.checkCurrent(); err != nil {
		return nil, err
	}
	// The replaced one is out of date, also when the new one can't be shown.
	if n.tag != nil {
		d.forgetTag(*n.tag)
	}
	if !d.extra.AllowNotifications {
		return nil, errNotificationsDisabled
	}
	if screensErr != nil {
		return nil, screensErr
	}
	var active []string
	for _, s := range screens {
		if s.active {
			active = append(active, s.user)
		}
	}
	if len(active) == 0 {
		return nil, errNobody
	}
	written := make(chan struct{}, len(d.streams))
	e := newEvent("notification", n)
	e.written = written
	if n.users = d.publish(active, e); len(n.users) == 0 {
		return nil, errNoProgram
	}
	d.notifications = append(d.notifications, n)
	if extra := len(d.notifications) - maxNotifications; extra > 0 {
		d.notifications = slices.Delete(d.notifications, 0, extra)
	}
	return written, nil
}

func (s *session) clearNotification(tag string) error {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	if err := s.checkCurrent(); err != nil {
		return err
	}
	s.d.forgetTag(tag)
	return nil
}

// publish returns the user of every stream that took the event. d.mu must be held.
func (d *daemon) publish(users []string, e event) (reached []string) {
	for s := range d.streams {
		if !slices.Contains(users, s.user) {
			continue
		}
		select {
		case s.events <- e:
			reached = append(reached, s.user)
		default:
			delete(d.streams, s)
			close(s.events)
		}
	}
	return reached
}

// forget removes notifications from the memory and from the desktop. d.mu must be held.
func (d *daemon) forget(match func(*notification) bool) {
	d.notifications = slices.DeleteFunc(d.notifications, func(n *notification) bool {
		if !match(n) {
			return false
		}
		d.publish(n.users, newEvent("clear", map[string]string{"id": n.ID}))
		return true
	})
}

func (d *daemon) forgetTag(tag string) {
	d.forget(func(n *notification) bool { return n.tag != nil && *n.tag == tag })
}

// answer sends a click on a button to Home Assistant. Each notification can be answered once.
func (d *daemon) answer(user string, id, action string) error {
	d.mu.Lock()
	i := slices.IndexFunc(d.notifications, func(n *notification) bool {
		return n.ID == id && !n.answering && slices.Contains(n.users, user) &&
			slices.ContainsFunc(n.Buttons, func(b button) bool { return b.Action == action })
	})
	if i < 0 {
		d.mu.Unlock()
		return errUnknown
	}
	n := d.notifications[i]
	var s *session
	if d.link.State == stateConnected && d.run != nil {
		s = d.run.session
	}
	if s == nil {
		d.mu.Unlock()
		return errNotSent
	}
	n.answering = true
	d.mu.Unlock()

	err := s.checkFresh()
	if errors.Is(err, errStale) {
		s.close(errStale, "", 0)
	}
	if err == nil {
		err = s.send(map[string]string{"type": "notification_action", "id": id, "action": action})
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		n.answering = false
		return errNotSent
	}
	d.forget(func(other *notification) bool { return other == n })
	return nil
}

func (d *daemon) openStream(user string) (*stream, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	open := 0
	for s := range d.streams {
		if s.user == user {
			open++
		}
	}
	if open >= maxStreams {
		return nil, errManyStreams
	}
	s := &stream{user, make(chan event, maxWaitingEvents)}
	d.streams[s] = struct{}{}
	return s, nil
}

func (d *daemon) closeStream(s *stream) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.streams, s)
}

func (d *daemon) getNotifications(w http.ResponseWriter, r *http.Request, _ []byte) error {
	user, err := peerUser(callerConn(r))
	if err != nil {
		return err
	}
	s, err := d.openStream(user)
	if err != nil {
		return err
	}
	defer d.closeStream(s)
	send := eventStream(w)
	if send(keepalive) != nil {
		return nil
	}
	ticker := time.NewTicker(keepaliveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case e, ok := <-s.events:
			if !ok || send(e.text) != nil {
				return nil
			}
			if e.written != nil {
				e.written <- struct{}{}
			}
		case <-ticker.C:
			if send(keepalive) != nil {
				return nil
			}
		}
	}
}

func (d *daemon) postNotificationAction(w http.ResponseWriter, r *http.Request, body []byte) error {
	user, err := peerUser(callerConn(r))
	if err != nil {
		return err
	}
	var request struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	if err := decodeStrict(body, &request); err != nil {
		return fail(http.StatusBadRequest, "invalid_request", err.Error())
	}
	if err := d.answer(user, request.ID, request.Action); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// eventStream returns a function that fails when the client is gone or has stopped reading.
func eventStream(w http.ResponseWriter) func(text string) error {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	control := http.NewResponseController(w)
	return func(text string) error {
		control.SetWriteDeadline(time.Now().Add(keepaliveInterval))
		if _, err := io.WriteString(w, text); err != nil {
			return err
		}
		return control.Flush()
	}
}
