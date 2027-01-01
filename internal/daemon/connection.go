package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
)

const (
	maxMessageSize = 32 << 10
	maxCommands    = 32

	closeReplaced      websocket.StatusCode = 4000
	closeProtocolError websocket.StatusCode = 4001

	stateNotPaired  = "not_paired"
	stateConnecting = "connecting"
	stateConnected  = "connected"

	byeShutdown = "shutdown"
	byeRestart  = "restart"
	byeSleep    = "sleep"
	byeUnpaired = "unpaired"
)

// timing holds the times from docs/protocol.md. Tests shorten them.
type timing struct {
	request  time.Duration // for pairing and for opening the WebSocket
	hello    time.Duration
	ping     time.Duration
	pong     time.Duration
	silence  time.Duration // the longest time since the last answered ping
	poll     time.Duration // changes of the host name and the network
	command  time.Duration // for carrying it out, the rest up to 8 seconds is for the status
	lock     time.Duration // for the desktop to confirm the lock or the unlocking
	show     time.Duration // for a program to get a notification
	report   time.Duration
	closing  time.Duration
	sleep    time.Duration // for letting the computer sleep
	retry    time.Duration
	retryMax time.Duration
	stable   time.Duration // a connection this old starts the series of retries again
	slow     time.Duration
	body     time.Duration // for the body of a request to the local API to arrive
}

var defaultTiming = timing{
	request:  10 * time.Second,
	hello:    10 * time.Second,
	ping:     15 * time.Second,
	pong:     8 * time.Second,
	silence:  25 * time.Second,
	poll:     15 * time.Second,
	command:  6 * time.Second,
	lock:     5 * time.Second,
	show:     time.Second,
	report:   7500 * time.Millisecond,
	closing:  1500 * time.Millisecond,
	sleep:    1800 * time.Millisecond,
	retry:    time.Second,
	retryMax: 30 * time.Second,
	stable:   30 * time.Second,
	slow:     6 * time.Minute,
	body:     10 * time.Second,
}

func (t timing) retryDelay(failures int, slow bool) time.Duration {
	if slow {
		return t.slow - rand.N(t.slow/3)
	}
	whole := t.retryMax
	if failures < 6 {
		whole = min(whole, t.retry<<(failures-1))
	}
	return max(t.retry, whole-rand.N(whole/2))
}

var (
	errHeld  = errors.New("interrupted by pairing")
	errStale = errors.New("the computer was asleep or the service was frozen")
)

// run keeps the computer connected with one key until it is stopped.
type run struct {
	d      *daemon
	to     pairing
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	// Guarded by d.mu.
	interrupt context.CancelCauseFunc // ends the attempt to connect
	session   *session
	stopped   bool
	bye       string
	code      websocket.StatusCode
}

func newRun(d *daemon, to pairing) *run {
	r := &run{d: d, to: to, done: make(chan struct{})}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	return r
}

// stop closes the connection, with a bye if there is a reason, and waits until nothing more happens on it.
func (r *run) stop(bye string, code websocket.StatusCode) {
	r.d.mu.Lock()
	r.stopped, r.bye, r.code = true, bye, code
	s := r.session
	r.cancel() // before anyone can see stopped
	r.d.mu.Unlock()
	if s != nil {
		s.close(nil, bye, code)
	}
	<-r.done
}

func (r *run) loop() {
	defer close(r.done)
	failures := 0
	for {
		s, err := r.open()
		if err == nil {
			opened := time.Now()
			err = s.serve()
			r.d.mu.Lock()
			r.session = nil
			r.d.mu.Unlock()
			if time.Since(opened) >= r.d.timing.stable {
				failures = 0
			}
		}
		if r.ctx.Err() != nil {
			return
		}
		switch err {
		case errHeld:
			continue
		case errStale:
			log.Print("connecting again: ", err)
			r.d.setState(r, stateConnecting, nil, nil)
			failures = 0
			continue
		}
		failure := &systemProblem{problem: *explain(err, r.to.Key)}
		var replaced *replacedError
		if errors.As(err, &replaced) {
			r.d.mu.Lock()
			system, _ := r.d.findSystem(replaced.agentID)
			r.d.mu.Unlock()
			failure.System = &system.name
		}
		r.d.setState(r, stateConnecting, failure, nil)
		failures++
		slow := failure.slow() || errors.Is(err, errUnauthorized)
		select {
		case <-r.ctx.Done():
			return
		case <-time.After(r.d.timing.retryDelay(failures, slow)):
		}
	}
}

// open connects, but not while a pairing request is running.
func (r *run) open() (*session, error) {
	d := r.d
	d.mu.Lock()
	for d.held {
		changed := d.changed
		d.mu.Unlock()
		select {
		case <-r.ctx.Done():
			return nil, r.ctx.Err()
		case <-changed:
		}
		d.mu.Lock()
	}
	ctx, interrupt := context.WithCancelCause(r.ctx)
	r.interrupt = interrupt
	d.mu.Unlock()
	defer interrupt(nil)

	s, err := d.dial(ctx, r.to)
	d.mu.Lock()
	r.interrupt = nil
	if err != nil {
		d.mu.Unlock()
		if context.Cause(ctx) == errHeld {
			return nil, errHeld
		}
		return nil, err
	}
	s.run = r
	r.session = s
	stopped := r.stopped
	d.mu.Unlock()
	if stopped { // stop came too early to see the session
		s.close(nil, r.bye, r.code)
	}
	return s, nil
}

func (d *daemon) dial(ctx context.Context, to pairing) (*session, error) {
	ctx, cancel := context.WithTimeout(ctx, d.timing.request)
	defer cancel()
	s := &session{d: d, commands: make(chan command, maxCommands),
		notifications: make(chan command, maxNotifications), reporting: newLock()}
	boot, monotonic := d.clocks()
	s.asleep = boot - monotonic

	connection := &exchange{ctx: ctx, want: http.StatusSwitchingProtocols, secret: to.Key}
	var err error
	s.ws, _, err = websocket.Dial(ctx, to.URL+basePath+"/connect", &websocket.DialOptions{
		HTTPClient:   &http.Client{Transport: connection},
		HTTPHeader:   http.Header{"Authorization": {"Bearer " + to.Key}},
		Subprotocols: []string{protocolVersion},
	})
	if err != nil {
		return nil, err
	}
	s.conn = connection.conn
	if s.ws.Subprotocol() != protocolVersion {
		s.conn.Close()
		s.ws.CloseNow()
		return nil, &problem{"unexpected_response", "The server didn't choose a protocol version"}
	}
	s.ws.SetReadLimit(-1) // read checks the size itself to close with the right code
	boot, _ = d.clocks()
	s.answered.Store(int64(boot))
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s, nil
}

type command struct {
	id           uint64
	action       string
	received     time.Time
	notification *notification // of notify
	tag          string        // of clear_notification
	agentID      string        // of restart_into
}

// session is one open WebSocket.
type session struct {
	d        *daemon
	run      *run
	ws       *websocket.Conn
	conn     net.Conn        // closing it ends every operation of ws at once
	ctx      context.Context // done when nothing more may be carried out
	cancel   context.CancelFunc
	commands chan command
	// The commands for notifications have an order of their own.
	notifications chan command

	asleep   time.Duration // time spent asleep since the boot, when connecting
	answered atomic.Int64  // CLOCK_BOOTTIME when the last answered ping was sent

	reporting lock // keeps an older status from being sent after a newer one
	last      *report

	sendMu   sync.Mutex
	finished bool

	closeOnce sync.Once
	err       error
}

// close ends the session because of err. Only the first call counts, the others wait for it.
// Without a code the connection is dropped.
func (s *session) close(err error, bye string, code websocket.StatusCode) {
	s.closeOnce.Do(func() {
		s.err = err
		s.cancel()
		if code == 0 {
			s.conn.Close()
			s.ws.CloseNow()
			return
		}
		timer := time.AfterFunc(s.d.timing.closing, func() { s.conn.Close() })
		defer timer.Stop()
		s.sendMu.Lock()
		if bye != "" {
			s.write(map[string]string{"type": "bye", "reason": bye})
		}
		s.finished = true
		s.sendMu.Unlock()
		s.ws.Close(code, "")
	})
}

// send returns an error that most callers ignore: readLoop notices a broken connection too.
func (s *session) send(message any) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.finished {
		return net.ErrClosed
	}
	return s.write(message)
}

// write must be called with sendMu held.
func (s *session) write(message any) error {
	data, err := json.Marshal(message)
	if err != nil {
		log.Printf("encode a message: %v", err)
		return err
	}
	// A context that ends would break the connection before the bye.
	return s.ws.Write(context.Background(), websocket.MessageText, data)
}

// serve returns why the session ended, nil when it was stopped.
func (s *session) serve() error {
	var loops sync.WaitGroup
	for _, loop := range []func(){s.pingLoop, s.statusLoop,
		func() { s.commandLoop(s.commands) }, func() { s.commandLoop(s.notifications) }} {
		loops.Add(1)
		go func() {
			defer loops.Done()
			loop()
		}()
	}
	s.readLoop()
	loops.Wait()
	return s.err
}

func protocolError(format string, args ...any) *problem {
	return &problem{"protocol_error", fmt.Sprintf(format, args...)}
}

func (s *session) readLoop() {
	greeting := time.AfterFunc(s.d.timing.hello, func() {
		s.close(protocolError("Home Assistant sent no hello in time"), "", closeProtocolError)
	})
	defer greeting.Stop()
	for {
		kind, reader, err := s.ws.Reader(context.Background())
		var data []byte
		if err == nil {
			data, err = io.ReadAll(io.LimitReader(reader, maxMessageSize+1))
		}
		if err != nil {
			s.close(closeReason(err), "", 0)
			return
		}
		switch {
		case len(data) > maxMessageSize:
			err = protocolError("Message longer than %d bytes", maxMessageSize)
		case kind != websocket.MessageText || !utf8.Valid(data):
			err = protocolError("Message isn't text")
		default:
			err = s.receive(data, greeting)
		}
		if err != nil {
			s.close(err, "", closeProtocolError)
			return
		}
	}
}

// replacedError tells which other system of this computer has connected.
type replacedError struct {
	*problem
	agentID string
}

func (e *replacedError) Unwrap() error { return e.problem }

func closeReason(err error) error {
	var closed websocket.CloseError
	if !errors.As(err, &closed) {
		return &problem{"connection_lost", "The connection was lost: " + err.Error()}
	}
	text := fmt.Sprintf("Home Assistant closed the connection with code %d %s", closed.Code, closed.Reason)
	switch closed.Code {
	case closeReplaced:
		replaced := &problem{"replaced", text}
		if id, ok := strings.CutPrefix(closed.Reason, "replaced "); ok && idPattern.MatchString(id) {
			return &replacedError{replaced, id}
		}
		return replaced
	case closeProtocolError:
		return &problem{"protocol_error", text}
	}
	return &problem{"connection_lost", text}
}

// field requires a field, unlike encoding/json. A pointer type also allows null.
func field[T any](message map[string]json.RawMessage, name string) (value T, err error) {
	raw, ok := message[name]
	_, nullable := any(value).(*string)
	if !ok || (!nullable && string(raw) == "null") || json.Unmarshal(raw, &value) != nil {
		return value, protocolError("Message with a missing or wrong field %q", name)
	}
	return value, nil
}

func (s *session) receive(data []byte, greeting *time.Timer) error {
	var message map[string]json.RawMessage
	if json.Unmarshal(data, &message) != nil {
		return protocolError("Message isn't a JSON object")
	}
	kind, err := field[string](message, "type")
	if err != nil {
		return err
	}
	switch kind {
	case "hello":
		version, err := field[string](message, "version")
		if err != nil {
			return err
		}
		path, err := field[*string](message, "device_path")
		if err != nil {
			return err
		}
		systems, err := parseSystems(message, s.d.agentID)
		if err != nil {
			return err
		}
		first := greeting.Stop()
		s.d.mu.Lock()
		if s.d.run == s.run {
			s.d.systems = s.d.withOwnSystem(systems)
		}
		s.d.mu.Unlock()
		page := s.run.to.URL
		if path != nil && len(*path) <= maxDevicePathSize && devicePathPattern.MatchString(*path) {
			page += *path
		}
		if s.d.setState(s.run, stateConnected, nil, &page) && first {
			log.Printf("connected to %s, integration %s", s.run.to.URL, foreignText(version, s.run.to.Key))
		}
		s.d.refreshBootEntries(s.ctx, 0) // fails only when the connection has been closed
	case "command":
		c := command{received: time.Now()}
		if c.id, err = field[uint64](message, "id"); err != nil {
			return err
		}
		if c.id == 0 {
			return protocolError("Command with the ID 0")
		}
		if c.action, err = field[string](message, "action"); err != nil {
			return err
		}
		queue := s.commands
		switch c.action {
		case "notify":
			queue = s.notifications
			c.notification, err = parseNotification(message, s.run.to.URL)
		case "clear_notification":
			queue = s.notifications
			c.tag, err = field[string](message, "tag")
		case "restart_into":
			c.agentID, err = field[string](message, "agent_id")
		}
		if err != nil {
			return err
		}
		select {
		case queue <- c:
		default:
			s.reply(c, errors.New("too many commands are waiting"))
		}
	}
	return nil
}

// checkFresh returns an error when nothing may be carried out any more, errStale when what
// has just been received may have waited for long.
func (s *session) checkFresh() error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	boot, monotonic := s.d.clocks()
	if boot-monotonic-s.asleep > time.Second || boot-time.Duration(s.answered.Load()) > s.d.timing.silence {
		return errStale
	}
	return nil
}

func (s *session) pingLoop() {
	ticker := time.NewTicker(s.d.timing.ping)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
		if err := s.checkFresh(); err != nil {
			s.close(err, "", 0)
			return
		}
		sent, _ := s.d.clocks()
		ctx, cancel := context.WithTimeout(context.Background(), s.d.timing.pong)
		err := s.ws.Ping(ctx)
		cancel()
		if err != nil {
			if !errors.Is(err, context.DeadlineExceeded) {
				// readLoop is about to find out why, e.g. from the close code.
				select {
				case <-s.ctx.Done():
				case <-time.After(time.Second):
				}
			}
			s.close(&problem{"connection_lost", "Home Assistant stopped answering"}, "", 0)
			return
		}
		s.answered.Store(int64(sent))
	}
}

// report is the status sent to Home Assistant, without the fields that are always sent.
type report struct {
	Version          string          `json:"version"`
	Hostname         string          `json:"hostname"`
	OS               string          `json:"os"`
	Shutdown         *shutdownStatus `json:"shutdown"`
	Locked           *bool           `json:"locked"`
	CanUnlock        bool            `json:"can_unlock"`
	MAC              *string         `json:"mac"`
	BootEntry        *string         `json:"boot_entry"`
	RestartTargets   []string        `json:"restart_targets"`
	RestartIntoError *targetProblem  `json:"restart_into_error"`
}

type targetProblem struct {
	AgentID string `json:"agent_id"`
	problem
}

func (r report) equal(other report) bool {
	a, _ := json.Marshal(r)
	b, _ := json.Marshal(other)
	return string(a) == string(b)
}

// canUnlock must be called with d.mu held.
func (s *session) canUnlock() bool {
	return s.d.config.unlockAllowed() && strings.HasPrefix(s.run.to.URL, "https://")
}

func (s *session) checkUnlock() error {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	if err := s.checkCurrent(); err != nil {
		return err
	}
	if !s.canUnlock() {
		return errUnlockNotAllowed
	}
	return nil
}

// sendStatus sends the status unless Home Assistant already has it.
func (s *session) sendStatus(ctx context.Context) error {
	if err := s.reporting.acquire(ctx); err != nil {
		return err
	}
	defer s.reporting.release()
	c, err := s.d.observe(ctx, s.conn.LocalAddr())
	if err != nil {
		return err
	}
	screens, err := s.d.system.screens(ctx)
	if err != nil {
		return err
	}
	r := report{Version: s.d.version, Hostname: c.hostname, OS: s.d.os, Locked: allLocked(screens), BootEntry: s.d.bootEntry}
	if c.shutdown != nil { // the name of the system is only for the local API
		r.Shutdown = &shutdownStatus{At: c.shutdown.At, Type: c.shutdown.Type}
	}
	if f := c.restartFailure; f != nil {
		r.RestartIntoError = &targetProblem{f.agentID, f.problem}
	}
	s.d.mu.Lock()
	r.CanUnlock = s.canUnlock()
	r.RestartTargets = s.d.restartTargets()
	s.d.mu.Unlock()
	if c.network != nil {
		r.MAC = &c.network.MAC
	}
	if s.last != nil && s.last.equal(r) {
		return nil
	}
	s.last = &r
	s.send(struct {
		Type string    `json:"type"`
		Time time.Time `json:"time"`
		report
	}{"status", time.Now().UTC().Truncate(time.Millisecond), r})
	return nil
}

func (s *session) statusLoop() {
	ticker := time.NewTicker(s.d.timing.poll)
	defer ticker.Stop()
	for {
		changed := s.d.changes()
		if err := s.sendStatus(s.ctx); err != nil && s.ctx.Err() == nil {
			log.Printf("the status can't be sent to Home Assistant: %v", err)
		}
		select {
		case <-s.ctx.Done():
			return
		case <-changed:
		case <-ticker.C:
		}
	}
}

func (s *session) commandLoop(queue <-chan command) {
	for {
		var c command
		select {
		case <-s.ctx.Done():
			return
		case c = <-queue:
		}
		err := s.checkFresh()
		if err == nil {
			ctx, cancel := context.WithDeadline(s.ctx, c.received.Add(s.d.timing.command))
			err = s.carryOut(ctx, c)
			cancel()
		}
		if errors.Is(err, errStale) {
			s.close(errStale, "", 0)
			return
		}
		if s.ctx.Err() != nil {
			return
		}
		if queue != s.notifications { // they don't change the status, and waiting for it could take long
			ctx, cancel := context.WithDeadline(s.ctx, c.received.Add(s.d.timing.report))
			if err := s.sendStatus(ctx); err != nil {
				log.Printf("the status can't be sent to Home Assistant: %v", err)
			}
			cancel()
		}
		s.reply(c, err)
	}
}

func (s *session) carryOut(ctx context.Context, c command) error {
	if err := ctx.Err(); err != nil {
		return err // it has waited for too long
	}
	switch c.action {
	case "notify":
		return s.showNotification(ctx, c.notification)
	case "clear_notification":
		return s.clearNotification(c.tag)
	case "shutdown":
		return s.d.scheduleShutdown(ctx, shutdownStatus{Type: typePowerOff}, "Home Assistant", s.checkFresh)
	case "restart":
		return s.d.scheduleShutdown(ctx, shutdownStatus{Type: typeReboot}, "Home Assistant", s.checkFresh)
	case "restart_into":
		next, err := s.d.restartTarget(ctx, c.agentID)
		if err != nil {
			return err
		}
		return s.d.scheduleShutdown(ctx, next, "Home Assistant", s.checkFresh)
	case "cancel_shutdown":
		return s.d.cancelShutdown(ctx, "Home Assistant", s.checkFresh)
	case "lock":
		return s.d.lockScreens(ctx, s.checkFresh)
	case "unlock":
		return s.d.unlockScreens(ctx, s.checkUnlock)
	}
	return &problem{"unknown_action", "Unknown action"}
}

func (s *session) reply(c command, err error) {
	result := struct {
		Type  string   `json:"type"`
		ID    uint64   `json:"id"`
		OK    bool     `json:"ok"`
		Error *problem `json:"error,omitempty"`
	}{Type: "result", ID: c.id, OK: err == nil}
	if err != nil && !errors.As(err, &result.Error) {
		result.Error = &problem{"internal", foreignText(err.Error(), s.run.to.Key)}
	}
	if err != nil {
		log.Printf("command %q from Home Assistant failed: %v", foreignText(c.action, s.run.to.Key), err)
	}
	s.send(result)
}

// computer is what both Home Assistant and the local programs are told about this computer.
type computer struct {
	hostname       string
	shutdown       *shutdownStatus
	restartFailure *restartFailure
	network        *networkInfo
}

// observe describes the interface that local belongs to, or the one with the default route.
func (d *daemon) observe(ctx context.Context, local net.Addr) (c computer, err error) {
	if c.hostname, err = os.Hostname(); err != nil {
		return c, err
	}
	pending, err := d.system.scheduled(ctx)
	if err != nil {
		return c, err
	}
	if pending != nil {
		c.shutdown = &shutdownStatus{At: timestamp(pending.At), Type: pending.Type, System: pending.System}
	}
	d.mu.Lock()
	c.restartFailure = d.restartFailure
	d.mu.Unlock()
	if address, ok := local.(*net.TCPAddr); ok {
		c.network = describeInterface(interfaceOf(address.IP, address.Zone))
	}
	if c.network == nil {
		c.network = describeInterface(defaultRouteInterface())
	}
	return c, nil
}
