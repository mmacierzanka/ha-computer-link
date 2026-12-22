package daemon

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	protocolVersion   = "ha-computer-link.v1"
	basePath          = "/api/ha_computer_link"
	maxResponseSize   = 64 << 10
	maxForeignText    = 200
	maxDevicePathSize = 256
)

var (
	machineIDPath = "/etc/machine-id"

	codePattern       = regexp.MustCompile(`^[0-9]{8}$`)
	errorCodePattern  = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	devicePathPattern = regexp.MustCompile(`^(/[A-Za-z0-9_-]+)+$`)
)

// errUnauthorized marks every 401, whatever its code.
var errUnauthorized = errors.New("unauthorized")

// problem is an error with a code from docs/protocol.md.
type problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (p *problem) Error() string { return p.Code + ": " + p.Message }

// slow tells whether only the user can fix the problem.
func (p *problem) slow() bool {
	switch p.Code {
	case "invalid_key", "agent_outdated", "integration_outdated", "replaced":
		return true
	}
	return false
}

// agentID identifies this computer without revealing its machine ID.
func agentID() (string, error) {
	data, err := os.ReadFile(machineIDPath)
	if err != nil {
		return "", err
	}
	id, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(id) != 16 {
		return "", fmt.Errorf("%s doesn't contain a machine ID", machineIDPath)
	}
	mac := hmac.New(sha256.New, id)
	mac.Write([]byte("ha-computer-link"))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// parseAddress returns the address of Home Assistant without trailing slashes.
func parseAddress(text string) (string, bool) {
	text = strings.TrimRightFunc(strings.TrimSpace(text), func(r rune) bool { return r == '/' || unicode.IsSpace(r) })
	u, err := url.Parse(text)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || strings.ContainsAny(text, "?#") {
		return "", false
	}
	if u.Port() != "" {
		if port, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || port == 0 {
			return "", false
		}
	}
	return u.Scheme + text[len(u.Scheme):], true
}

// foreignText makes text from the other side safe to log and to show, and keeps the secret out of it.
func foreignText(text, secret string) string {
	text = strings.ReplaceAll(text, secret, "[secret]")
	text = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, text)
	runes := []rune(strings.Join(strings.Fields(text), " "))
	return string(runes[:min(len(runes), maxForeignText)])
}

// exchange is one request to Home Assistant over a connection of its own.
type exchange struct {
	ctx    context.Context // the transport would let a dial outlive its request
	want   int             // any other HTTP status is an error
	secret string          // the code or the key sent
	conn   net.Conn        // the TCP connection
}

// RoundTrip turns every unwanted response into a problem, so redirects are never followed.
func (e *exchange) RoundTrip(r *http.Request) (*http.Response, error) {
	transport := &http.Transport{
		DialContext:            e.dial,
		DialTLSContext:         e.dialTLS,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: maxResponseSize,
	}
	resp, err := transport.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != e.want {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("%w: %w", errUnauthorized, refusal(resp))
		}
		return nil, refusal(resp)
	}
	return resp, nil
}

func (e *exchange) dial(_ context.Context, network, address string) (net.Conn, error) {
	// A bit less than the limit of the whole request, so that a slow DNS server is reported as such.
	deadline, _ := e.ctx.Deadline()
	dialer := net.Dialer{Deadline: deadline.Add(-time.Until(deadline) / 5)}
	conn, err := dialer.DialContext(e.ctx, network, address)
	if err == nil {
		e.conn = conn
	}
	return conn, err
}

type handshakeError struct{ error }

func (e handshakeError) Unwrap() error { return e.error }

func (e *exchange) dialTLS(ctx context.Context, network, address string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	conn, err := e.dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	secure := tls.Client(conn, &tls.Config{ServerName: host, NextProtos: []string{"http/1.1"}})
	if err := secure.HandshakeContext(e.ctx); err != nil {
		conn.Close()
		return nil, handshakeError{err}
	}
	return secure, nil
}

func refusal(resp *http.Response) *problem {
	var body []byte
	// After 101 the body is the open connection, which has no time limit.
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ = io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	}
	var answer struct {
		Error struct{ Code, Message string }
	}
	if json.Unmarshal(body, &answer) == nil && errorCodePattern.MatchString(answer.Error.Code) {
		return &problem{answer.Error.Code, answer.Error.Message}
	}
	switch code := resp.StatusCode; {
	case code >= 300 && code < 400:
		return &problem{"redirected", "The address redirects to " + resp.Header.Get("Location")}
	case code == http.StatusNotFound:
		return &problem{"integration_not_found", "The integration was not found at this address"}
	case code == http.StatusForbidden:
		return &problem{"address_blocked", "Home Assistant or a proxy blocks this computer"}
	case code >= 502 && code <= 504:
		return &problem{"cannot_connect", "A proxy can't reach Home Assistant: HTTP " + resp.Status}
	default:
		return &problem{"unexpected_response", "Unexpected response: HTTP " + resp.Status}
	}
}

// explain finds the code for a failed request.
func explain(err error, secret string) *problem {
	var known *problem
	if errors.As(err, &known) {
		return &problem{known.Code, foreignText(known.Message, secret)}
	}
	var wrapped *url.Error
	if errors.As(err, &wrapped) {
		err = wrapped.Err // without the address, which only makes the text longer
	}
	var (
		dns         *net.DNSError
		name        x509.HostnameError
		invalid     x509.CertificateInvalidError
		certificate *tls.CertificateVerificationError
		handshake   handshakeError
		network     net.Error
	)
	code := "unexpected_response"
	switch {
	case errors.As(err, &dns):
		code = "cannot_resolve"
	case errors.As(err, &name):
		code = "certificate_name"
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		code = "certificate_expired"
	case errors.As(err, &certificate):
		code = "certificate_untrusted"
	case errors.As(err, &network) && network.Timeout():
		code = "cannot_connect"
	case errors.As(err, &handshake):
		code = "not_https"
	case errors.As(err, &network), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		code = "cannot_connect"
	}
	return &problem{code, foreignText(err.Error(), secret)}
}

// requestKey exchanges the code from Home Assistant for a key.
func (d *daemon) requestKey(ctx context.Context, address, code string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, d.timing.request)
	defer cancel()
	hostname, err := os.Hostname()
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{
		"code":      code,
		"agent_id":  d.agentID,
		"hostname":  hostname,
		"protocols": []string{protocolVersion},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address+basePath+"/pair", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Transport: &exchange{ctx: ctx, want: http.StatusOK, secret: code}}
	resp, err := client.Do(req)
	if err != nil {
		return "", explain(err, code)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return "", explain(err, code)
	}
	var answer struct{ Key string }
	if json.Unmarshal(data, &answer) != nil || !validKey(answer.Key) {
		return "", &problem{"unexpected_response", "The answer contains no valid key"}
	}
	return answer.Key, nil
}
