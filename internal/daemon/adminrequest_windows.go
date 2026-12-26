package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"time"

	"golang.org/x/sys/windows"
)

const (
	requestPipe      = `\\.\pipe\ha-computer-link-request-`
	requestPatience  = 10 * time.Second
	servicePatience  = 5 * time.Minute // other requests to pair may come first
	maxAdminLineSize = maxBodySize + 1024
)

var requestIDPattern = regexp.MustCompile(`^[0-9A-Fa-f]{32}$`)

// AdminRequest passes one request of a GUI to the service, see "Elevated helper on Windows" in
// docs/api.md. sid is the user of the GUI. No error contains anything of the request.
func AdminRequest(id, sid string) error {
	if err := windows.SetDefaultDllDirectories(windows.LOAD_LIBRARY_SEARCH_SYSTEM32); err != nil {
		return err
	}
	if !requestIDPattern.MatchString(id) || !validSID(sid) {
		return errors.New("invalid arguments")
	}
	return passRequest(requestPipe+id, sid, DefaultSocket, superuser, requestPatience)
}

// validSID leaves out abbreviations such as "BA".
func validSID(text string) bool {
	sid, err := windows.StringToSid(text)
	return err == nil && sid.String() == text
}

// passRequest gets the request from a pipe of user and sends it to one of owner.
func passRequest(requests, user, service, owner string, patience time.Duration) error {
	deadline := time.Now().Add(patience)
	start, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	gui, err := dialPipe(start, requests, user)
	if err != nil {
		return err
	}
	defer gui.Close()
	gui.SetDeadline(deadline)
	if _, err := io.WriteString(gui, `{"ready":true}`+"\n"); err != nil {
		return err
	}
	line, err := bufio.NewReader(io.LimitReader(gui, maxAdminLineSize)).ReadBytes('\n')
	if err != nil {
		return errors.New("no request came")
	}
	var request struct {
		Method string
		Path   string
		Body   json.RawMessage
	}
	if json.Unmarshal(line, &request) != nil || !forAdministrators(request.Method, request.Path) {
		return errors.New("the request isn't one for administrators")
	}
	if string(request.Body) == "null" {
		request.Body = nil
	}

	gui.SetDeadline(time.Time{})
	ctx, cancel := context.WithTimeout(context.Background(), servicePatience)
	defer cancel()
	go func() {
		io.Copy(io.Discard, gui) // until the GUI gives up
		cancel()
	}()
	answer, err := json.Marshal(askService(ctx, service, owner, request.Method, request.Path, request.Body))
	if err != nil {
		return errors.New("the answer can't be encoded")
	}
	gui.SetWriteDeadline(time.Now().Add(requestPatience))
	_, err = gui.Write(append(answer, '\n'))
	return err
}

func forAdministrators(method, path string) bool {
	return slices.ContainsFunc((&daemon{}).routes(), func(r route) bool {
		return (r.access == administrator || r.access == pairingAdministrator) && r.method == method && r.path == path
	})
}

// adminAnswer has no status when the service isn't running or isn't the real one.
type adminAnswer struct {
	Status *int            `json:"status"`
	Body   json.RawMessage `json:"body"`
}

func askService(ctx context.Context, service, owner, method, path string, body []byte) (answer adminAnswer) {
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, requestPatience)
			defer cancel()
			return dialPipe(ctx, service, owner)
		},
	}
	request, err := http.NewRequestWithContext(ctx, method, "http://localhost"+path, bytes.NewReader(body))
	if err != nil {
		return answer
	}
	resp, err := transport.RoundTrip(request)
	if err != nil {
		return answer
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodySize))
	if err != nil {
		return answer
	}
	answer.Status = &resp.StatusCode
	if json.Valid(data) {
		answer.Body = data
	}
	return answer
}
