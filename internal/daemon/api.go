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
	"syscall"
	"time"
)

const (
	maxBodySize       = 64 << 10
	keepaliveInterval = 15 * time.Second
	keepalive         = ": keepalive\n\n"
	soPeerPIDFD       = 0x4d // SO_PEERPIDFD, missing from package syscall
)

type access int

const (
	everyone access = iota
	administrator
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
		{"DELETE", "/v1/shutdown", everyone, d.deleteShutdown},
		{"GET", "/v1/notifications", everyone, d.getNotifications},
		{"POST", "/v1/notifications/action", everyone, d.postNotificationAction},
		{"GET", "/v1/settings", everyone, d.getSettings},
		{"PATCH", "/v1/settings", administrator, d.patchSettings},
		{"POST", "/v1/pairing", administrator, d.postPairing},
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
		if rt.access == administrator {
			if err := d.checkAdministrator(r); err != nil {
				return err
			}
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

// onSocket runs f with the socket of the caller.
func onSocket(r *http.Request, f func(fd int) error) error {
	raw, err := r.Context().Value(connKey{}).(*net.UnixConn).SyscallConn()
	if err != nil {
		return err
	}
	var failure error
	err = raw.Control(func(fd uintptr) { failure = f(int(fd)) })
	return errors.Join(err, failure)
}

func peerUID(r *http.Request) (uid uint32, err error) {
	err = onSocket(r, func(fd int) error {
		peer, err := syscall.GetsockoptUcred(fd, syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if err == nil {
			uid = peer.Uid
		}
		return err
	})
	return uid, err
}

func (d *daemon) checkAdministrator(r *http.Request) error {
	uid, err := peerUID(r)
	if err != nil {
		return err
	}
	if uid == 0 || uid == d.ownUID {
		return nil
	}
	pidfd := -1
	err = onSocket(r, func(fd int) (err error) {
		// Unlike a PID, a pidfd can't end up pointing at another process.
		pidfd, err = syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, soPeerPIDFD)
		return err
	})
	if err != nil {
		return fmt.Errorf("identify the calling process: %w", err)
	}
	defer syscall.Close(pidfd)
	ok, err := d.system.authorize(r.Context(), uid, pidfd)
	if err != nil {
		return err
	}
	if !ok {
		return fail(http.StatusForbidden, "forbidden", "Administrator authorization was refused")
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
	At   time.Time `json:"at"`
	Type string    `json:"type"`
}

type linkStatus struct {
	State   string     `json:"state"`
	Since   *time.Time `json:"since"`
	URL     *string    `json:"url"`
	PageURL *string    `json:"page_url"`
	Error   *problem   `json:"error"`
}

type status struct {
	Version       string          `json:"version"`
	Hostname      string          `json:"hostname"`
	Shutdown      *shutdownStatus `json:"shutdown"`
	Network       *networkInfo    `json:"network"`
	HomeAssistant linkStatus      `json:"home_assistant"`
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
	return status{d.version, c.hostname, c.shutdown, c.network, link}, nil
}

func (d *daemon) getStatus(w http.ResponseWriter, r *http.Request, _ []byte) error {
	s, err := d.status(r.Context())
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, s)
}

func (d *daemon) deleteShutdown(w http.ResponseWriter, r *http.Request, _ []byte) error {
	if err := d.cancelShutdown(r.Context(), func() error { return nil }); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (d *daemon) getEvents(w http.ResponseWriter, r *http.Request, _ []byte) error {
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

func (d *daemon) getSettings(w http.ResponseWriter, _ *http.Request, _ []byte) error {
	d.mu.Lock()
	current := d.config.settings
	d.mu.Unlock()
	return writeJSON(w, http.StatusOK, current)
}

func (d *daemon) patchSettings(w http.ResponseWriter, _ *http.Request, body []byte) error {
	saved, err := d.updateSettings(body)
	if err != nil {
		return err
	}
	log.Print("settings changed")
	return writeJSON(w, http.StatusOK, saved)
}

func (d *daemon) updateSettings(body []byte) (settings, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	next := d.config
	// Decoding over a copy keeps the omitted fields.
	if err := decodeStrict(body, &next.settings); err != nil {
		return settings{}, fail(http.StatusBadRequest, "invalid_request", err.Error())
	}
	if !validDelay(next.ShutdownDelaySeconds) {
		return settings{}, fail(http.StatusUnprocessableEntity, "invalid_delay",
			fmt.Sprintf("shutdown_delay_seconds must be between %d and %d", minDelay, maxDelay))
	}
	if err := next.save(d.configPath); err != nil {
		return settings{}, err
	}
	d.config = next
	d.announce()
	return next.settings, nil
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
