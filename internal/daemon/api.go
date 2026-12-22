package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"
)

const (
	maxBodySize       = 64 << 10
	keepaliveInterval = 15 * time.Second
	soPeerPIDFD       = 0x4d // SO_PEERPIDFD, missing from package syscall
)

type access int

const (
	unavailable access = iota
	open
	token
	administrator
)

type route struct {
	method, path   string
	network, local access
	handle         func(http.ResponseWriter, *http.Request, []byte) error
}

func (d *daemon) routes() []route {
	return []route{
		{"GET", "/v1/ping", open, open, d.ping},
		{"GET", "/v1/status", token, open, d.getStatus},
		{"POST", "/v1/shutdown", token, unavailable, d.postShutdown},
		{"DELETE", "/v1/shutdown", token, open, d.deleteShutdown},
		{"GET", "/v1/events", unavailable, open, d.getEvents},
		{"GET", "/v1/settings", unavailable, open, d.getSettings},
		{"PATCH", "/v1/settings", unavailable, administrator, d.patchSettings},
		{"POST", "/v1/token", unavailable, administrator, d.postToken},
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

func (d *daemon) handler(network bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := d.dispatch(w, r, network)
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

func (d *daemon) dispatch(w http.ResponseWriter, r *http.Request, network bool) error {
	var allowed []string
	for _, rt := range d.routes() {
		if rt.path != r.URL.Path {
			continue
		}
		need := rt.local
		if network {
			need = rt.network
		}
		if rt.method != r.Method {
			if need != unavailable {
				allowed = append(allowed, rt.method)
			}
			continue
		}
		if need == unavailable {
			return fail(http.StatusNotFound, "not_found", "Not available on this transport")
		}
		// net/http notices a client that hangs up only after the body has been read.
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodySize))
		if err != nil {
			return fail(http.StatusBadRequest, "invalid_request", err.Error())
		}
		switch need {
		case token:
			err = d.checkToken(w, r)
		case administrator:
			err = d.checkAdministrator(r)
		}
		if err != nil {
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

func (d *daemon) checkToken(w http.ResponseWriter, r *http.Request) error {
	scheme, value, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	d.mu.Lock()
	stored := d.config.Token
	d.mu.Unlock()
	if stored == nil || !strings.EqualFold(scheme, "Bearer") ||
		subtle.ConstantTimeCompare([]byte(hashToken(value)), []byte(stored.SHA256)) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		return fail(http.StatusUnauthorized, "unauthorized", "Missing or invalid token")
	}

	now := now()
	name := requestInterface(r)
	d.mu.Lock()
	d.lastContact = &now
	d.lastInterface = name
	d.mu.Unlock()
	d.notify()
	return nil
}

type connKey struct{}

func withConn(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, connKey{}, conn)
}

func (d *daemon) checkAdministrator(r *http.Request) error {
	raw, err := r.Context().Value(connKey{}).(*net.UnixConn).SyscallConn()
	if err != nil {
		return err
	}
	var peer *syscall.Ucred
	var peerErr, pidfdErr error
	pidfd := -1
	err = raw.Control(func(fd uintptr) {
		peer, peerErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		// Unlike a PID, a pidfd can't end up pointing at another process.
		pidfd, pidfdErr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, soPeerPIDFD)
	})
	if pidfdErr == nil && pidfd >= 0 {
		defer syscall.Close(pidfd)
	}
	if err := errors.Join(err, peerErr); err != nil {
		return err
	}
	if peer.Uid == 0 || peer.Uid == d.ownUID {
		return nil
	}
	if pidfdErr != nil {
		return fmt.Errorf("identify the calling process: %w", pidfdErr)
	}
	ok, err := d.system.authorize(r.Context(), peer.Uid, pidfd)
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

type shutdownStatus struct {
	At time.Time `json:"at"`
}

type listenerStatus struct {
	Port  int      `json:"port"`
	HTTPS bool     `json:"https"`
	Error *problem `json:"error"`
}

type tokenStatus struct {
	Configured bool       `json:"configured"`
	CreatedAt  *time.Time `json:"created_at"`
}

type status struct {
	Version     string          `json:"version"`
	Hostname    string          `json:"hostname"`
	Shutdown    *shutdownStatus `json:"shutdown"`
	Network     *networkInfo    `json:"network"`
	Listener    listenerStatus  `json:"listener"`
	Token       tokenStatus     `json:"token"`
	LastContact *time.Time      `json:"last_contact"`
}

func (d *daemon) status(r *http.Request) (status, error) {
	hostname, err := os.Hostname()
	if err != nil {
		return status{}, err
	}
	at, err := d.system.scheduled(r.Context())
	if err != nil {
		return status{}, err
	}

	d.mu.Lock()
	s := status{
		Version:     d.version,
		Hostname:    hostname,
		Listener:    listenerStatus{d.port, d.config.HTTPS.Enabled, d.listenerError},
		LastContact: d.lastContact,
	}
	if d.config.Token != nil {
		s.Token = tokenStatus{true, &d.config.Token.CreatedAt}
	}
	name := d.lastInterface
	d.mu.Unlock()

	if !at.IsZero() {
		s.Shutdown = &shutdownStatus{timestamp(at)}
	}
	if own := requestInterface(r); own != "" {
		name = own
	}
	if s.Network = describeInterface(name); s.Network == nil {
		s.Network = describeInterface(defaultRouteInterface())
	}
	return s, nil
}

// requestInterface returns "" for the local socket.
func requestInterface(r *http.Request) string {
	if addr, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok {
		return interfaceOf(addr.IP, addr.Zone)
	}
	return ""
}

func (d *daemon) getStatus(w http.ResponseWriter, r *http.Request, _ []byte) error {
	s, err := d.status(r)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, s)
}

func (d *daemon) postShutdown(w http.ResponseWriter, r *http.Request, _ []byte) error {
	d.shutdownMu.Lock()
	defer d.shutdownMu.Unlock()
	d.mu.Lock()
	delay := time.Duration(d.config.ShutdownDelaySeconds) * time.Second
	d.mu.Unlock()

	pending, err := d.system.scheduled(r.Context())
	if err != nil {
		return err
	}
	// Whole seconds, rounded up, so that the reported time is the exact one.
	at := timestamp(time.Now().Add(delay + time.Second - 1))
	if !pending.IsZero() && !pending.After(at) {
		return writeJSON(w, http.StatusOK, shutdownStatus{timestamp(pending)})
	}
	if err := d.system.schedule(r.Context(), at); errors.Is(err, errBlocked) {
		return fail(http.StatusConflict, "blocked", "Another program is blocking shutdown")
	} else if err != nil {
		return err
	}
	log.Printf("power-off scheduled for %s by %s", at.Format(time.RFC3339), r.RemoteAddr)
	return writeJSON(w, http.StatusAccepted, shutdownStatus{at})
}

func (d *daemon) deleteShutdown(w http.ResponseWriter, r *http.Request, _ []byte) error {
	d.shutdownMu.Lock()
	defer d.shutdownMu.Unlock()
	// Cancelling blindly would also drop a scheduled reboot.
	pending, err := d.system.scheduled(r.Context())
	if err != nil {
		return err
	}
	if !pending.IsZero() {
		if err := d.system.cancel(r.Context()); err != nil {
			return err
		}
		log.Print("power-off cancelled")
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (d *daemon) getEvents(w http.ResponseWriter, r *http.Request, _ []byte) error {
	control := http.NewResponseController(w)
	send := func(text string) error {
		control.SetWriteDeadline(time.Now().Add(keepaliveInterval))
		if _, err := io.WriteString(w, text); err != nil {
			return err
		}
		return control.Flush()
	}
	keepalive := time.NewTicker(keepaliveInterval)
	defer keepalive.Stop()

	var last []byte
	for {
		d.mu.Lock()
		changed := d.changed
		d.mu.Unlock()

		s, err := d.status(r)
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
			if last == nil {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Cache-Control", "no-store")
			}
			last = data
			if send("event: status\ndata: "+string(data)+"\n\n") != nil {
				return nil
			}
		}

		select {
		case <-r.Context().Done():
			return nil
		case <-changed:
		case <-keepalive.C:
			// Checking the status again also catches changes nobody announces, e.g. of the network.
			if send(": keepalive\n\n") != nil {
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
	d.syncListener()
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
	var patch struct{ HTTPS json.RawMessage }
	if err := json.Unmarshal(body, &patch); err != nil {
		return settings{}, err
	}
	// A broken certificate must not get in the way of changing something else.
	if patch.HTTPS != nil {
		failure := checkPaths(next.HTTPS)
		if failure == nil && next.HTTPS.Enabled {
			_, failure = loadCertificate(next.HTTPS, time.Now())
		}
		if failure != nil {
			return settings{}, &apiError{http.StatusUnprocessableEntity, *failure}
		}
	}
	if err := next.save(d.configPath); err != nil {
		return settings{}, err
	}
	d.config = next
	return next.settings, nil
}

func (d *daemon) postToken(w http.ResponseWriter, _ *http.Request, _ []byte) error {
	secret := make([]byte, 32)
	rand.Read(secret) // never fails since Go 1.24
	value := base64.RawURLEncoding.EncodeToString(secret)
	created := now()

	d.mu.Lock()
	next := d.config
	next.Token = &storedToken{hashToken(value), created}
	err := next.save(d.configPath)
	if err == nil {
		d.config = next
	}
	d.mu.Unlock()
	if err != nil {
		return err
	}
	log.Print("new token created")
	d.notify()
	return writeJSON(w, http.StatusCreated, struct {
		Token     string    `json:"token"`
		CreatedAt time.Time `json:"created_at"`
	}{value, created})
}

func hashToken(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func now() time.Time { return timestamp(time.Now()) }

func timestamp(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }

func writeJSON(w http.ResponseWriter, code int, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v) // fails only when the client is gone
	return nil
}
