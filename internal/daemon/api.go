package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	maxBodySize       = 64 << 10
	keepaliveInterval = 15 * time.Second
	keepalive         = ": keepalive\n\n"
)

type access int

const (
	everyone access = iota
	localCancel
	localRestart
	administrator
	pairingAdministrator // an administrator whose prompt says that it is about pairing
)

type route struct {
	method, path string
	access       access
	handle       func(http.ResponseWriter, *http.Request, []byte) error
}

func (d *daemon) routes() []route {
	return []route{
		{"GET", "/v1/ping", everyone, d.ping},
		{"GET", "/v1/status", everyone, d.getStatus},
		{"GET", "/v1/events", everyone, d.getEvents},
		{"DELETE", "/v1/shutdown", localCancel, d.deleteShutdown},
		{"POST", "/v1/restart-into", localRestart, d.postRestartInto},
		{"GET", "/v1/notifications", everyone, d.getNotifications},
		{"POST", "/v1/notifications/action", everyone, d.postNotificationAction},
		{"GET", "/v1/systems", everyone, d.getSystems},
		{"GET", "/v1/settings", everyone, d.getSettings},
		{"PATCH", "/v1/settings", administrator, d.patchSettings},
		{"POST", "/v1/pairing", pairingAdministrator, d.postPairing},
		{"DELETE", "/v1/pairing", administrator, d.deletePairing},
	}
}

type apiError struct {
	status int
	problem
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func fail(status int, code, message string) error {
	return &apiError{status, problem{code, message}}
}

func (d *daemon) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := d.dispatch(w, r)
		if err == nil {
			return
		}
		var apiErr *apiError
		if !errors.As(err, &apiErr) {
			if r.Context().Err() == nil {
				log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
			}
			apiErr = &apiError{http.StatusInternalServerError, problem{"internal", err.Error()}}
		}
		writeJSON(w, apiErr.status, map[string]problem{"error": apiErr.problem})
	})
}

func (d *daemon) dispatch(w http.ResponseWriter, r *http.Request) error {
	// It stays for a request that is refused, because net/http then reads the rest of the body.
	control := http.NewResponseController(w)
	if err := control.SetReadDeadline(time.Now().Add(d.timing.body)); err != nil {
		return err
	}
	var allowed []string
	for _, rt := range d.routes() {
		if rt.path != r.URL.Path {
			continue
		}
		if rt.method != r.Method {
			allowed = append(allowed, rt.method)
			continue
		}
		// net/http notices a client that hangs up only after the body has been read.
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodySize))
		if err != nil {
			return fail(http.StatusBadRequest, "invalid_request", err.Error())
		}
		// Otherwise it would cut the password prompt and the event streams.
		if err := control.SetReadDeadline(time.Time{}); err != nil {
			return err
		}
		if err := d.check(r, rt.access); err != nil {
			return err
		}
		return rt.handle(w, r, body)
	}
	if allowed != nil {
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		return fail(http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
	}
	return fail(http.StatusNotFound, "not_found", "Unknown endpoint")
}

type connKey struct{}

func withConn(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, connKey{}, conn)
}

// callerConn returns the connection to the program that sent the request.
func callerConn(r *http.Request) net.Conn {
	return r.Context().Value(connKey{}).(net.Conn)
}

// check returns an error unless the caller may use an endpoint with this access.
func (d *daemon) check(r *http.Request, to access) error {
	if to == everyone {
		return nil
	}
	conn := callerConn(r)
	user, err := peerUser(conn)
	if err != nil {
		return err
	}
	if user == superuser || user == d.ownUser {
		return nil
	}
	ok, err := d.system.authorize(r.Context(), conn, to)
	if err != nil {
		return err
	}
	if !ok {
		return fail(http.StatusForbidden, "forbidden", "Authorization was refused")
	}
	return nil
}

func (d *daemon) ping(w http.ResponseWriter, _ *http.Request, _ []byte) error {
	return writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

const (
	typePowerOff = "poweroff"
	typeReboot   = "reboot"
)

type shutdownStatus struct {
	At     time.Time `json:"at"`
	Type   string    `json:"type"`
	System *string   `json:"system,omitempty"` // the name of the one that a restart goes into, nil for any other countdown

	agentID string // of that system, "" for any other countdown
	// orphan is a restart that may do nothing at its end, because this process hasn't scheduled it.
	orphan bool
}

// describe is for the log.
func (s shutdownStatus) describe() string {
	if s.System == nil {
		return s.Type
	}
	return "restart into " + foreignText(*s.System, "")
}

// systemProblem is a problem that may be about another system of this computer.
type systemProblem struct {
	problem
	System *string `json:"system,omitempty"`
}

type linkStatus struct {
	State   string         `json:"state"`
	Since   *time.Time     `json:"since"`
	URL     *string        `json:"url"`
	PageURL *string        `json:"page_url"`
	Error   *systemProblem `json:"error"`
}

type status struct {
	Version          string          `json:"version"`
	Hostname         string          `json:"hostname"`
	OS               string          `json:"os"`
	Shutdown         *shutdownStatus `json:"shutdown"`
	RestartIntoError *systemProblem  `json:"restart_into_error"`
	Network          *networkInfo    `json:"network"`
	HomeAssistant    linkStatus      `json:"home_assistant"`
}

func (d *daemon) status(ctx context.Context) (status, error) {
	d.mu.Lock()
	link := d.link
	var local net.Addr
	if d.run != nil && d.run.session != nil {
		local = d.run.session.conn.LocalAddr()
	}
	d.mu.Unlock()
	c, err := d.observe(ctx, local)
	if err != nil {
		return status{}, err
	}
	s := status{Version: d.version, Hostname: c.hostname, OS: d.os, Shutdown: c.shutdown, Network: c.network, HomeAssistant: link}
	if f := c.restartFailure; f != nil {
		s.RestartIntoError = &systemProblem{f.problem, f.system}
	}
	return s, nil
}

func (d *daemon) getStatus(w http.ResponseWriter, r *http.Request, _ []byte) error {
	s, err := d.status(r.Context())
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, s)
}

func (d *daemon) deleteShutdown(w http.ResponseWriter, r *http.Request, _ []byte) error {
	user, err := peerUser(callerConn(r))
	if err != nil {
		return err
	}
	if err := d.cancelShutdown(r.Context(), "user "+user, func() error { return nil }); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (d *daemon) postRestartInto(w http.ResponseWriter, r *http.Request, body []byte) error {
	var request struct {
		AgentID *string `json:"agent_id"`
	}
	if err := decodeStrict(body, &request); err != nil {
		return fail(http.StatusBadRequest, "invalid_request", err.Error())
	}
	if request.AgentID == nil || *request.AgentID == "" {
		return fail(http.StatusBadRequest, "invalid_request", "agent_id is required")
	}
	next, err := d.restartTarget(r.Context(), *request.AgentID)
	if errors.Is(err, errNoBootEntry) {
		return fail(http.StatusUnprocessableEntity, errNoBootEntry.Code, errNoBootEntry.Message)
	}
	if err != nil {
		return err
	}
	if err := d.scheduleShutdown(r.Context(), next, "a local program", func() error { return nil }); err != nil {
		if errors.Is(err, errBlocked) {
			return fail(http.StatusConflict, errBlocked.Code, errBlocked.Message)
		}
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// openEvents counts a stream of /v1/events until closeEvents.
func (d *daemon) openEvents(user string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.eventStreams[user] >= maxStreams {
		return errManyStreams
	}
	d.eventStreams[user]++
	return nil
}

func (d *daemon) closeEvents(user string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.eventStreams[user]--
}

func (d *daemon) getEvents(w http.ResponseWriter, r *http.Request, _ []byte) error {
	user, err := peerUser(callerConn(r))
	if err != nil {
		return err
	}
	if err := d.openEvents(user); err != nil {
		return err
	}
	defer d.closeEvents(user)
	send := eventStream(w)
	ticker := time.NewTicker(keepaliveInterval)
	defer ticker.Stop()

	var last []byte
	for {
		d.mu.Lock()
		changed := d.changed
		d.mu.Unlock()

		s, err := d.status(r.Context())
		if err != nil {
			if last == nil {
				return err
			}
			log.Printf("event stream closed: %v", err)
			return nil
		}
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		if !bytes.Equal(data, last) {
			last = data
			if send("event: status\ndata: "+string(data)+"\n\n") != nil {
				return nil
			}
		}

		select {
		case <-r.Context().Done():
			return nil
		case <-changed:
		case <-ticker.C:
			// Checking the status again also catches changes nobody announces, e.g. of the network.
			if send(keepalive) != nil {
				return nil
			}
		}
	}
}

// localSettings are all settings, also those that aren't in config.json.
type localSettings struct {
	settings
	extraSettings
	BootEntries choices `json:"boot_entries"`
}

func (d *daemon) getSettings(w http.ResponseWriter, _ *http.Request, _ []byte) error {
	d.mu.Lock()
	current := localSettings{d.config.settings, d.extra, d.choices}
	d.mu.Unlock()
	return writeJSON(w, http.StatusOK, current)
}

func (d *daemon) patchSettings(w http.ResponseWriter, r *http.Request, body []byte) error {
	saved, err := d.updateSettings(r.Context(), body)
	if err != nil {
		return err
	}
	log.Print("settings changed")
	return writeJSON(w, http.StatusOK, saved)
}

func (d *daemon) updateSettings(ctx context.Context, body []byte) (localSettings, error) {
	var request localSettings
	if decodeStrict(body, &request) == nil && request.BootEntries != nil {
		// checkChoices needs the present entries, but reading them must not hold d.mu.
		if _, err := d.refreshBootEntries(ctx, 0); err != nil {
			return localSettings{}, err
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	// Decoding over a copy keeps the omitted fields, but would add to a map.
	next := localSettings{settings: d.config.settings, extraSettings: d.extra}
	if err := decodeStrict(body, &next); err != nil {
		return localSettings{}, fail(http.StatusBadRequest, "invalid_request", err.Error())
	}
	for _, delay := range []struct {
		name  string
		value int
	}{
		{"shutdown_delay_seconds", next.ShutdownDelaySeconds},
		{"restart_delay_seconds", next.RestartDelaySeconds},
		{"restart_into_delay_seconds", next.RestartIntoDelaySeconds},
	} {
		if !validDelay(delay.value) {
			return localSettings{}, fail(http.StatusUnprocessableEntity, "invalid_delay",
				fmt.Sprintf("%s must be between %d and %d", delay.name, minDelay, maxDelay))
		}
	}
	if next.BootEntries != nil {
		if err := d.checkChoices(next.BootEntries); err != nil {
			return localSettings{}, err
		}
	}
	if next.BootEntries == nil {
		next.BootEntries = d.choices
	} else {
		if err := saveFile(d.systemsPath, systemsFile{next.BootEntries}); err != nil {
			return localSettings{}, err
		}
		d.choices = next.BootEntries
	}
	if next.extraSettings != d.extra || (next.ShutdownDelaySeconds != d.config.ShutdownDelaySeconds && !d.settingsSaved) {
		if err := saveFile(d.settingsPath, next.extraSettings); err != nil {
			return localSettings{}, err
		}
		d.extra = next.extraSettings
		d.settingsSaved = true
	}
	if next.settings != d.config.settings {
		config := d.config
		config.settings = next.settings
		if err := config.save(d.configPath); err != nil {
			return localSettings{}, err
		}
		d.config = config
	}
	d.announce()
	return next, nil
}

func (d *daemon) postPairing(w http.ResponseWriter, r *http.Request, body []byte) error {
	var request struct {
		URL  string `json:"url"`
		Code string `json:"code"`
	}
	if err := decodeStrict(body, &request); err != nil {
		return fail(http.StatusBadRequest, "invalid_request", err.Error())
	}
	err := d.pair(r.Context(), request.URL, request.Code)
	var failure *problem
	if errors.As(err, &failure) {
		log.Printf("pairing failed: %v", failure)
		status := http.StatusBadGateway
		if failure.Code == "invalid_url" || failure.Code == "invalid_code" {
			status = http.StatusUnprocessableEntity
		}
		return &apiError{status, *failure}
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (d *daemon) deletePairing(w http.ResponseWriter, r *http.Request, _ []byte) error {
	if err := d.unpair(context.WithoutCancel(r.Context())); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func now() time.Time { return timestamp(time.Now()) }

func timestamp(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }

func writeJSON(w http.ResponseWriter, code int, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v) // fails only when the client is gone
	return nil
}
