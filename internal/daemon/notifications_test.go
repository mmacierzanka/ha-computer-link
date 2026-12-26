package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const testButton = `{"action": "OPEN", "title": "Secret button", "link": "/secret"}`

func notificationID(id int) string { return fmt.Sprintf("%032x", id) }

// notify returns the command with the given ID, which is also that of the notification.
// The later one of two fields with the same name counts.
func notify(id int, changes string) string {
	fields := `"id": "` + notificationID(id) + `", "title": null, "message": "Secret text", "tag": null, "link": null, "buttons": [` + testButton + `]`
	if changes != "" {
		fields += ", " + changes
	}
	return fmt.Sprintf(`{"type": "command", "id": %d, "action": "notify", "notification": {%s}}`, id, fields)
}

func user(id string) screen { return screen{id: id, user: id, active: true} }

// users changes who uses the computer. Another user in the background keeps the status the same.
func (f *fixture) users(screens ...screen) {
	f.system.set(func() { f.system.sessions = append(screens, screen{id: "background", user: "99"}) })
}

func connectUsed(t *testing.T, ha *homeAssistant) (*fixture, *haConnection) {
	t.Helper()
	f := pairedFixture(t, ha)
	f.users()
	f.start()
	return f, f.greet(ha)
}

// program shows notifications to one user.
type program struct {
	t      *testing.T
	stream *stream
	events chan string // kind and ID
}

func (f *fixture) program(user string) *program {
	f.t.Helper()
	s, err := f.openStream(user)
	if err != nil {
		f.t.Fatal(err)
	}
	p := &program{f.t, s, make(chan string, 2*maxWaitingEvents)}
	go func() {
		for e := range s.events {
			lines := strings.Split(e.text, "\n")
			var data struct{ ID string }
			json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "data: ")), &data)
			p.events <- strings.TrimPrefix(lines[0], "event: ") + " " + data.ID
			if e.written != nil {
				e.written <- struct{}{}
			}
		}
	}()
	return p
}

func (p *program) expect(kind string, id int) {
	p.t.Helper()
	want := kind + " " + notificationID(id)
	select {
	case got := <-p.events:
		if got != want {
			p.t.Errorf("user %s got %q, want %q", p.stream.user, got, want)
		}
	case <-time.After(patience):
		p.t.Fatalf("user %s didn't get %q", p.stream.user, want)
	}
}

func (p *program) expectNothing() {
	p.t.Helper()
	time.Sleep(20 * time.Millisecond)
	if len(p.events) > 0 {
		p.t.Errorf("user %s got %q", p.stream.user, <-p.events)
	}
}

func (c *haConnection) result(id int, code any) map[string]any {
	c.t.Helper()
	got := c.receive("result")
	if got["id"] != float64(id) || got["ok"] != (code == nil) || errorCode(got) != code {
		c.t.Errorf("got %v, want %d with %v", got, id, code)
	}
	return got
}

func (c *haConnection) expectAnswer(id int, action string) {
	c.t.Helper()
	if got := c.receive("notification_action"); got["id"] != notificationID(id) || got["action"] != action || len(got) != 3 {
		c.t.Errorf("got %v", got)
	}
}

func TestNotification(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	ha := newHomeAssistant(t)
	f, c := connectUsed(t, ha)
	f.users(user(ownUser()))
	client := f.localClient()
	resp, err := client.Get("http://localhost/v1/notifications")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("headers: %v", resp.Header)
	}
	lines := bufio.NewScanner(resp.Body)
	expect := func(want ...string) {
		t.Helper()
		for _, line := range append(want, "") {
			if !lines.Scan() || lines.Text() != line {
				t.Fatalf("got %q, want %q", lines.Text(), line)
			}
		}
	}
	expect(": keepalive")
	id := notificationID(1)
	c.send(notify(1, `"title": "Secret title", "message": "a\nb", "tag": "secret-tag", "link": "https://secret.example.com/"`))
	expect("event: notification", `data: {"id":"`+id+`","title":"Secret title","message":"a\nb","link":"https://secret.example.com/",`+
		`"buttons":[{"action":"OPEN","title":"Secret button","link":"`+ha.address()+`/secret"}],"urgency":"normal"}`)
	c.result(1, nil)

	click := func(body string, status int, code any) {
		t.Helper()
		if got, answer := f.do(client, "http://localhost/v1/notifications/action", "POST", body); got != status || errorCode(answer) != code {
			t.Errorf("%s: %d %v, want %d %v", body, got, answer, status, code)
		}
	}
	good := `{"id": "` + id + `", "action": "OPEN"}`
	click(`{"id": "`+id+`", "action": null}`, 400, "invalid_request")
	click(`{"id": "`+id+`", "action": "OPEN", "uid": 0}`, 400, "invalid_request")
	click(`{"id": "`+id+`", "action": "CLOSE"}`, 404, "unknown_notification")
	click(`{}`, 404, "unknown_notification")
	click(good, 204, nil)
	c.expectAnswer(1, "OPEN")
	expect("event: clear", `data: {"id":"`+id+`"}`)
	click(good, 404, "unknown_notification")

	c.send(notify(2, `"title": null, "buttons": []`))
	expect("event: notification", `data: {"id":"`+notificationID(2)+`","title":null,"message":"Secret text","link":null,"buttons":[],"urgency":"normal"}`)
	c.result(2, nil)

	f.users()
	c.send(notify(3, ""))
	c.result(3, "not_shown")
	c.send(notify(4, `"buttons": "Secret"`))
	c.waitClosed(closeProtocolError)
	f.stop()
	if text := strings.ToLower(logged.String()); strings.Contains(text, "secret") || strings.Contains(text, "open") {
		t.Errorf("logged the content:\n%s", logged.String())
	}
}

func TestWhoGetsNotification(t *testing.T) {
	f, c := connectUsed(t, newHomeAssistant(t))
	message := func(id int) string {
		t.Helper()
		return c.result(id, "not_shown")["error"].(map[string]any)["message"].(string)
	}
	one, background := f.program("1"), f.program("99")
	c.send(notify(1, ""))
	if got := message(1); got != errNobody.Message {
		t.Error(got)
	}
	f.users(user("2"))
	c.send(notify(2, ""))
	if got := message(2); got != errNoProgram.Message {
		t.Error(got)
	}
	background.expectNothing()

	// Two seats, and two programs of one user.
	f.users(user("1"), user("2"))
	again, two := f.program("1"), f.program("2")
	c.send(notify(3, ""))
	c.result(3, nil)
	for _, p := range []*program{one, again, two} {
		p.expect("notification", 3)
	}
	background.expectNothing()

	if err := f.answer("99", notificationID(3), "OPEN"); err != errUnknown {
		t.Errorf("another user answered: %v", err)
	}
	f.users(user("3")) // whoever got it can still answer
	if err := f.answer("2", notificationID(3), "OPEN"); err != nil {
		t.Error(err)
	}
	c.expectAnswer(3, "OPEN")
	for _, p := range []*program{one, again, two} {
		p.expect("clear", 3)
	}
	background.expectNothing()
	if err := f.answer("1", notificationID(3), "OPEN"); err != errUnknown {
		t.Errorf("a second answer: %v", err)
	}
}

func TestProgramThatDoesNotRead(t *testing.T) {
	ha := newHomeAssistant(t)
	f := pairedFixture(t, ha)
	f.timing.show = 50 * time.Millisecond
	f.users(user("1"))
	f.start()
	c := f.greet(ha)
	stuck, err := f.openStream("1")
	if err != nil {
		t.Fatal(err)
	}
	c.send(notify(1, ""))
	c.result(1, "not_shown")
	if err := f.answer("1", notificationID(1), "OPEN"); err != errUnknown {
		t.Error(err)
	}
	if first, second := <-stuck.events, <-stuck.events; !strings.HasPrefix(first.text, "event: notification\n") || !strings.HasPrefix(second.text, "event: clear\n") {
		t.Errorf("%q, %q", first.text, second.text)
	}

	f.mu.Lock()
	for range maxWaitingEvents + 1 {
		f.publish([]string{"1"}, event{})
	}
	open := len(f.streams)
	f.mu.Unlock()
	if open != 0 {
		t.Error("the stream is still open")
	}
	f.closeStream(stuck)
}

func TestStreamLimit(t *testing.T) {
	f := newFixture(t)
	var last *stream
	for range maxStreams {
		var err error
		if last, err = f.openStream("1"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.openStream("1"); err != errManyStreams {
		t.Errorf("too many: %v", err)
	}
	if _, err := f.openStream("2"); err != nil {
		t.Errorf("another user: %v", err)
	}
	f.closeStream(last)
	if _, err := f.openStream("1"); err != nil {
		t.Errorf("after closing one: %v", err)
	}
}

func TestNotificationTags(t *testing.T) {
	f, c := connectUsed(t, newHomeAssistant(t))
	one, two := f.program("1"), f.program("2")
	f.users(user("1"))
	c.send(notify(1, `"tag": "a"`))
	c.send(notify(2, `"tag": "b"`))
	c.result(1, nil)
	c.result(2, nil)
	one.expect("notification", 1)
	one.expect("notification", 2)
	c.send(notify(3, `"tag": "a"`))
	c.result(3, nil)
	one.expect("clear", 1)
	one.expect("notification", 3)

	f.users(user("2")) // the other user's notification is replaced too
	c.send(notify(4, `"tag": "a"`))
	c.result(4, nil)
	one.expect("clear", 3)
	two.expect("notification", 4)
	f.users()
	c.send(notify(5, `"tag": "a"`))
	c.result(5, "not_shown")
	two.expect("clear", 4)

	for _, id := range []int{6, 7} { // the second time there is none
		c.send(fmt.Sprintf(`{"type": "command", "id": %d, "action": "clear_notification", "tag": "b"}`, id))
		c.result(id, nil)
	}
	one.expect("clear", 2)
	one.expectNothing()
	two.expectNothing()
	if len(f.notifications) != 0 {
		t.Errorf("%d are still remembered", len(f.notifications))
	}
}

func TestAnswerWithoutConnection(t *testing.T) {
	ha := newHomeAssistant(t)
	f := pairedFixture(t, ha)
	var mu sync.Mutex
	var slept time.Duration
	f.clocks = func() (time.Duration, time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		boot, monotonic := clocks()
		return boot + slept, monotonic
	}
	f.users(user("1"))
	f.start()
	c := f.greet(ha)
	p := f.program("1")
	c.send(notify(1, ""))
	c.result(1, nil)
	p.expect("notification", 1)

	mu.Lock()
	slept = 2 * time.Second
	mu.Unlock()
	if err := f.answer("1", notificationID(1), "OPEN"); err != errNotSent {
		t.Errorf("after sleep: %v", err)
	}
	c.waitClosed(-1)
	c = f.greet(ha)
	f.prepareForSleep(true)
	c.receive("bye")
	if err := f.answer("1", notificationID(1), "OPEN"); err != errNotSent {
		t.Errorf("without a connection: %v", err)
	}
	p.expectNothing()
	f.prepareForSleep(false)
	c = f.greet(ha)
	if err := f.answer("1", notificationID(1), "OPEN"); err != nil {
		t.Errorf("connected again: %v", err)
	}
	c.expectAnswer(1, "OPEN")
	p.expect("clear", 1)
}

func TestNewPairingForgetsNotifications(t *testing.T) {
	ha := newHomeAssistant(t)
	f, c := connectUsed(t, ha)
	f.users(user("1"))
	p := f.program("1")
	for i, change := range []func() (int, any){
		func() (int, any) { return f.pair(ha.address(), testCode) },
		func() (int, any) { status, _ := f.local("DELETE", "/v1/pairing", ""); return status, nil },
	} {
		id, old := i+1, c
		c.send(notify(id, ""))
		c.result(id, nil)
		p.expect("notification", id)
		if status, code := change(); status != 204 {
			t.Fatalf("%d %v", status, code)
		}
		p.expect("clear", id)
		if i == 0 {
			old.receive("bye")
			old.waitClosed(websocket.StatusNormalClosure)
			c = f.greet(ha)
		}
		if err := f.answer("1", notificationID(id), "OPEN"); err != errUnknown {
			t.Error(err)
		}
	}
	// A notification that was being handled at that moment.
	s := &session{d: f.daemon, run: newRun(f.daemon, pairing{})}
	if err := s.showNotification(context.Background(), &notification{}); err != errOldPairing || len(f.notifications) != 0 {
		t.Errorf("%v, %d are remembered", err, len(f.notifications))
	}
}

func TestLastNotificationsAreRemembered(t *testing.T) {
	f, c := connectUsed(t, newHomeAssistant(t))
	f.users(user("1"))
	p := f.program("1")
	for id := 1; id <= maxNotifications+1; id++ {
		c.send(notify(id, ""))
		c.result(id, nil)
		p.expect("notification", id)
	}
	if err := f.answer("1", notificationID(1), "OPEN"); err != errUnknown {
		t.Errorf("the oldest: %v", err)
	}
	if err := f.answer("1", notificationID(2), "OPEN"); err != nil {
		t.Errorf("the second: %v", err)
	}
	p.expect("clear", 2)
	f.local("DELETE", "/v1/pairing", "")
	for id := 3; id <= maxNotifications+1; id++ {
		p.expect("clear", id)
	}
}

func TestNotificationsDoNotWait(t *testing.T) {
	f, c := connectUsed(t, newHomeAssistant(t))
	p := f.program("1")
	f.users(user("1"))
	c.send(`{"type": "command", "id": 1, "action": "lock"}`)
	c.send(notify(2, ""))
	c.result(2, nil)
	p.expect("notification", 2)
	f.system.set(func() { f.system.sessions = []screen{{id: "1", user: "1", active: true, locked: true}} })
	f.notify()
	c.receive("status")
	c.result(1, nil)

	// The status can't be found out, but nobody waits for it.
	f.system.set(func() { f.system.hang = true })
	defer f.system.set(func() { f.system.hang = false })
	c.send(`{"type": "command", "id": 3, "action": "restart"}`)
	c.send(notify(4, ""))
	c.result(4, nil)

	// The other way round: nobody confirms the notification.
	f.system.set(func() { f.system.hang = false })
	c.receive("status")
	c.result(3, nil)
	f.closeStream(p.stream)
	if _, err := f.openStream("1"); err != nil {
		t.Fatal(err)
	}
	c.send(notify(5, ""))
	c.send(`{"type": "command", "id": 6, "action": "cancel_shutdown"}`)
	c.receive("status")
	c.result(6, nil)
	c.result(5, "not_shown")
}

func TestLinks(t *testing.T) {
	const address = "https://ha.example.com/path"
	long := "/" + strings.Repeat("a", maxLinkSize-1)
	for link, want := range map[string]string{
		"/lovelace/door?kiosk":              address + "/lovelace/door?kiosk",
		"/":                                 address + "/",
		"/a//b/...#/../x":                   address + "/a//b/...#/../x",
		"/a?next=//evil.example.com/..":     address + "/a?next=//evil.example.com/..",
		"/%2f/100%":                         address + "/%2f/100%",
		long:                                address + long,
		"http://192.0.2.1:8123/a?b#c":       "http://192.0.2.1:8123/a?b#c",
		"https://example.com":               "https://example.com",
		"HTTPS://example.com/../100%?u=a@b": "https://example.com/../100%?u=a@b",
		"http://[2001:db8::1]/":             "http://[2001:db8::1]/",

		"":                                     "",
		long + "a":                             "",
		"lovelace":                             "",
		"//evil.example.com":                   "",
		"/../x":                                "",
		"/a/./b":                               "",
		"/a/..":                                "",
		"/a/..?x":                              "",
		"/a/%2e%2E/b":                          "",
		"/a/.%2e#x":                            "",
		`/\evil.example.com`:                   "",
		"/a b":                                 "",
		"/a\n":                                 "",
		"/ą":                                   "",
		"/a\"b":                                "",
		"/<b>":                                 "",
		"https://":                             "",
		"https:///example.com":                 "",
		"https:example.com":                    "",
		"https://:443/":                        "",
		"https://?example.com":                 "",
		"https://user@example.com":             "",
		"https://@example.com":                 "",
		"https://good.com:x@example.com/":      "",
		"https://example.com:x/":               "",
		"https://exam%70le.com/":               "",
		"javascript:alert(1)":                  "",
		"javascript://example.com/%0aalert(1)": "",
		"file:///etc/passwd":                   "",
		"app://com.example":                    "",
		" https://example.com":                 "",
	} {
		got := ""
		if complete := completeLink(&link, address); complete != nil {
			got = *complete
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", link, got, want)
		}
	}
	if completeLink(nil, address) != nil {
		t.Error("null became a link")
	}
}

func TestUrgency(t *testing.T) {
	for changes, want := range map[string]string{
		"":                       "normal",
		`"urgency": "low"`:       "low",
		`"urgency": "normal"`:    "normal",
		`"urgency": "critical"`:  "critical",
		`"urgency": "Critical"`:  "normal",
		`"urgency": ""`:          "normal",
		`"urgency": null`:        "normal",
		`"urgency": 2`:           "normal",
		`"urgency": ["low"]`:     "normal",
		`"urgency": {"low": 1}`:  "normal",
		`"brand_new": {"a": []}`: "normal",
	} {
		var message map[string]json.RawMessage
		if err := json.Unmarshal([]byte(notify(1, changes)), &message); err != nil {
			t.Fatal(err)
		}
		if n, err := parseNotification(message, ""); err != nil || n.Urgency != want {
			t.Errorf("%s: %+v, %v, want %q", changes, n, err, want)
		}
	}
}

func TestNotificationsAreNotReadByOthers(t *testing.T) {
	requireNonRoot(t)
	f, c := connectUsed(t, newHomeAssistant(t))
	own := ownUser()
	f.users(user("another"))
	other := f.program("another")
	client := f.localClient()
	resp, err := client.Get("http://localhost/v1/notifications")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	c.send(notify(1, ""))
	c.result(1, nil)
	other.expect("notification", 1)
	status, body := f.do(client, "http://localhost/v1/notifications/action", http.MethodPost, `{"id": "`+notificationID(1)+`", "action": "OPEN"}`)
	if status != 404 || errorCode(body) != "unknown_notification" {
		t.Errorf("%d %v", status, body)
	}
	f.users(user(own))
	c.send(notify(2, ""))
	c.result(2, nil)
	lines := bufio.NewScanner(resp.Body)
	for lines.Scan() && !strings.HasPrefix(lines.Text(), "data: ") {
	}
	if !strings.Contains(lines.Text(), notificationID(2)) {
		t.Errorf("the first one that this user got is %q", lines.Text())
	}
}

func TestNotificationsDisabled(t *testing.T) {
	f, c := connectUsed(t, newHomeAssistant(t))
	f.users(user("1"))
	p := f.program("1")

	c.send(notify(1, `"tag": "a"`))
	c.send(notify(2, `"tag": "b"`))
	c.result(1, nil)
	c.result(2, nil)
	p.expect("notification", 1)
	p.expect("notification", 2)

	if code, body := f.local("PATCH", "/v1/settings", `{"allow_notifications": false}`); code != 200 || body["allow_notifications"] != false {
		t.Fatalf("disable notifications: %d %v", code, body)
	}
	// Already-shown notifications stay until closed, answered or cleared.
	p.expectNothing()

	c.send(notify(3, ""))
	c.result(3, "notifications_disabled")
	p.expectNothing()

	// A new notification with the same tag still clears the outdated one.
	c.send(notify(4, `"tag": "a"`))
	c.result(4, "notifications_disabled")
	p.expect("clear", 1)
	p.expectNothing()

	// clear_notification still works while disabled.
	c.send(`{"type": "command", "id": 5, "action": "clear_notification", "tag": "b"}`)
	c.result(5, nil)
	p.expect("clear", 2)
	p.expectNothing()

	if code, body := f.local("PATCH", "/v1/settings", `{"allow_notifications": true}`); code != 200 || body["allow_notifications"] != true {
		t.Fatalf("enable notifications: %d %v", code, body)
	}
	c.send(notify(6, ""))
	c.result(6, nil)
	p.expect("notification", 6)
}
