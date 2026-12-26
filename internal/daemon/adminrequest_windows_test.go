package daemon

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// settingsWindow stands in for the GUI on the other end of the helper.
type settingsWindow struct {
	net.Listener
	t *testing.T
}

func newSettingsWindow(t *testing.T, name string) *settingsWindow {
	t.Helper()
	l, err := listenPipe(name, "O:"+ownUser()+"D:P(A;;FA;;;BA)(A;;FA;;;"+ownUser()+")")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return &settingsWindow{l, t}
}

// request returns the answer, "" when the helper closes the connection without one.
func (w *settingsWindow) request(line string) string {
	w.t.Helper()
	conn, err := w.Accept()
	if err != nil {
		w.t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(patience))
	reader := bufio.NewReader(conn)
	if ready, err := reader.ReadString('\n'); ready != `{"ready":true}`+"\n" {
		w.t.Fatalf("first line %q, %v", ready, err)
	}
	if user, err := peerUser(conn); err != nil || user != ownUser() {
		w.t.Errorf("the helper runs as %s, %v", user, err)
	}
	io.WriteString(conn, line+"\n")
	answer, err := io.ReadAll(reader)
	if err != nil {
		w.t.Errorf("answer: %v", err)
	}
	return string(answer)
}

func (w *settingsWindow) helper(service, owner string) <-chan error {
	done := make(chan error, 1)
	go func() { done <- passRequest(w.Addr().String(), ownUser(), service, owner, patience) }()
	return done
}

// received returns what the next client sends until it closes the connection. One that was gone
// before anyone accepted it is left out, so close the listener before waiting for the result.
func (w *settingsWindow) received() <-chan string {
	got := make(chan string, 1)
	go func() {
		conn, err := w.Accept()
		if err != nil {
			got <- ""
			return
		}
		defer conn.Close()
		data, _ := io.ReadAll(conn)
		got <- string(data)
	}()
	return got
}

func TestAdminRequest(t *testing.T) {
	f := newFixture(t)
	f.config.HomeAssistant = &pairing{"https://ha.example.com", testKey, f.agentID}
	service := testPipeName()
	l, err := listenLocal(service)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: f.handler(), ConnContext: withConn}
	go server.Serve(l)
	defer server.Close()

	for _, tc := range []struct{ request, answer string }{
		{`{"method":"PATCH","path":"/v1/settings","body":{"shutdown_delay_seconds":60}}`, `{"status":200,"body":{"shutdown_delay_seconds":60,"restart_delay_seconds":15,"restart_into_delay_seconds":15,"allow_notifications":true,"boot_entries":{}}}` + "\n"},
		{`{"method":"PATCH","path":"/v1/settings","body":{"shutdown_delay_seconds":1}}`, `{"status":422,"body":{"error":{"code":"invalid_delay","message":"shutdown_delay_seconds must be between 5 and 600"}}}` + "\n"},
		{`{"method":"DELETE","path":"/v1/pairing","body":null}`, `{"status":204,"body":null}` + "\n"},
		{`{"method":"DELETE","path":"/v1/shutdown","body":null}`, ""},
		{`{"method":"POST","path":"/v1/restart-into","body":{"agent_id":"` + windowsID + `"}}`, ""},
		{`{"method":"GET","path":"/v1/settings","body":null}`, ""},
		{`{"method":"POST","path":"/v1/pairing/../shutdown","body":null}`, ""},
		{`{"method":"POST","path":"http://ha.example.com/v1/pairing","body":null}`, ""},
		{`secret`, ""},
	} {
		w := newSettingsWindow(t, testPipeName())
		done := w.helper(service, ownUser())
		if answer := w.request(tc.request); answer != tc.answer {
			t.Errorf("%s: %q, want %q", tc.request, answer, tc.answer)
		}
		if err := <-done; (err == nil) != (tc.answer != "") || err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", tc.request, err)
		}
	}
	if f.config.HomeAssistant != nil {
		t.Error("still paired")
	}
}

func TestAdminRequestWithoutTheRealService(t *testing.T) {
	const request = `{"method":"POST","path":"/v1/pairing","body":{"url":"https://ha.example.com","code":"12345678"}}`
	const nothing = `{"status":null,"body":null}` + "\n"
	w := newSettingsWindow(t, testPipeName())
	done := w.helper(testPipeName(), ownUser())
	if answer := w.request(request); answer != nothing {
		t.Errorf("not running: %q", answer)
	}
	<-done

	fake := newSettingsWindow(t, testPipeName())
	got := fake.received()
	w = newSettingsWindow(t, testPipeName())
	done = w.helper(fake.Addr().String(), superuser)
	if answer := w.request(request); answer != nothing {
		t.Errorf("not the real one: %q", answer)
	}
	<-done
	fake.Close()
	if data := <-got; data != "" {
		t.Errorf("the fake service got %q", data)
	}
}

func TestAdminRequestEnds(t *testing.T) {
	const short = 300 * time.Millisecond
	service, own := testPipeName(), ownUser()
	if err := passRequest(testPipeName(), own, service, own, patience); err == nil {
		t.Error("without a settings window")
	}

	w := newSettingsWindow(t, testPipeName())
	got := w.received()
	if err := passRequest(w.Addr().String(), superuser, service, own, patience); err != errForeignPipe {
		t.Errorf("the pipe of someone else: %v", err)
	}
	w.Close()
	if data := <-got; data != "" {
		t.Errorf("someone else got %q", data)
	}

	w = newSettingsWindow(t, testPipeName())
	got = w.received()
	start := time.Now()
	if err := passRequest(w.Addr().String(), own, service, own, short); err == nil || time.Since(start) < short/2 {
		t.Errorf("no request: %v after %s", err, time.Since(start))
	}
	if data := <-got; data != `{"ready":true}`+"\n" {
		t.Errorf("before giving up: %q", data)
	}

	done := w.helper(service, own)
	conn, err := w.Accept()
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Error("closed by the settings window, but no error")
		}
	case <-time.After(patience / 2):
		t.Error("the helper goes on after the settings window has closed the connection")
	}
}

func TestAdminRequestArguments(t *testing.T) {
	const id, sid = "0123456789abcdef0123456789abcdef", "S-1-5-21-1-2-3-1001"
	for _, args := range [][2]string{{"", sid}, {id[1:], sid}, {id + "0", sid}, {id[:30] + `\x`, sid}, {id, ""}, {id, "BA"}, {id, "S-1-5-21-"}, {id, sid + " "}} {
		if err := AdminRequest(args[0], args[1]); err == nil || err.Error() != "invalid arguments" {
			t.Errorf("%q: %v", args, err)
		}
	}
	if err := AdminRequest(id, sid); err == nil || err.Error() == "invalid arguments" {
		t.Errorf("valid ones: %v", err)
	}
}

// TestAdminRequestToTheUsualPipe checks the names and the owner that the released program uses.
func TestAdminRequestToTheUsualPipe(t *testing.T) {
	if os.Getenv(systemTests) == "" {
		t.Skip("only in CI, because a real service may have the pipe")
	}
	enableRestorePrivilege(t)
	l, err := listenPipe(DefaultSocket, "O:SYD:P(A;;FA;;;SY)(A;;FA;;;BA)")
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	server := &http.Server{Handler: f.handler(), ConnContext: withConn}
	go server.Serve(l)
	defer server.Close()
	const id = "0123456789abcdef0123456789abcdef"
	w := newSettingsWindow(t, requestPipe+id)
	done := make(chan error, 1)
	go func() { done <- AdminRequest(id, ownUser()) }()
	if answer := w.request(`{"method":"DELETE","path":"/v1/pairing"}`); answer != `{"status":204,"body":null}`+"\n" {
		t.Errorf("got %q", answer)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
}
