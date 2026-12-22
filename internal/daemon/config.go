package daemon

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	defaultPort  = 8127
	defaultDelay = 15
	minDelay     = 5
	maxDelay     = 600
)

type httpsSettings struct {
	Enabled  bool   `json:"enabled"`
	CertFile string `json:"cert_file"`
	KeyFile  string `json:"key_file"`
}

type settings struct {
	ShutdownDelaySeconds int           `json:"shutdown_delay_seconds"`
	HTTPS                httpsSettings `json:"https"`
}

type storedToken struct {
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
}

type config struct {
	Port int `json:"port"`
	settings
	Token *storedToken `json:"token,omitempty"`
}

func loadConfig(path string) (config, error) {
	cfg := config{Port: defaultPort, settings: settings{ShutdownDelaySeconds: defaultDelay}}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := decodeStrict(data, &cfg); err != nil {
		return cfg, fmt.Errorf("%s is corrupt: %w", path, err)
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return cfg, fmt.Errorf("%s is corrupt: port %d is outside 1-65535", path, cfg.Port)
	}
	if !validDelay(cfg.ShutdownDelaySeconds) {
		return cfg, fmt.Errorf("%s is corrupt: shutdown_delay_seconds %d is outside %d-%d", path, cfg.ShutdownDelaySeconds, minDelay, maxDelay)
	}
	if cfg.Token != nil {
		if hash, err := hex.DecodeString(cfg.Token.SHA256); err != nil || len(hash) != 32 {
			return cfg, fmt.Errorf("%s is corrupt: token.sha256 is not a SHA-256 hash", path)
		}
	}
	return cfg, nil
}

func (c config) save(path string) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	// Without this a power loss could bring a replaced token back.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func validDelay(seconds int) bool {
	return seconds >= minDelay && seconds <= maxDelay
}

// decodeStrict accepts exactly one JSON value without unknown fields. It also
// rejects null, which encoding/json would silently ignore.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("unexpected data after the JSON value")
	}
	tokens := json.NewDecoder(bytes.NewReader(data))
	for {
		token, err := tokens.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if token == nil {
			return errors.New("null is not allowed")
		}
	}
}
