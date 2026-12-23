package daemon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	defaultDelay = 15
	minDelay     = 5
	maxDelay     = 600
)

type settings struct {
	ShutdownDelaySeconds int  `json:"shutdown_delay_seconds"`
	AllowUnlock          bool `json:"allow_unlock"`
}

// pairing is what the service needs to connect to Home Assistant.
type pairing struct {
	URL     string `json:"url"`
	Key     string `json:"key"`
	AgentID string `json:"agent_id"`
}

type config struct {
	settings
	HomeAssistant *pairing `json:"home_assistant,omitempty"`
}

func loadConfig(path string) (config, error) {
	cfg := config{settings: settings{ShutdownDelaySeconds: defaultDelay}}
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
	if !validDelay(cfg.ShutdownDelaySeconds) {
		return cfg, fmt.Errorf("%s is corrupt: shutdown_delay_seconds %d is outside %d-%d", path, cfg.ShutdownDelaySeconds, minDelay, maxDelay)
	}
	if ha := cfg.HomeAssistant; ha != nil {
		if address, ok := parseAddress(ha.URL); !ok || address != ha.URL {
			return cfg, fmt.Errorf("%s is corrupt: home_assistant.url is not a valid address", path)
		}
		if !validKey(ha.Key) {
			return cfg, fmt.Errorf("%s is corrupt: home_assistant.key is not a valid key", path)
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
	// Without this a power loss could bring a replaced key back.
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

func validKey(key string) bool {
	secret, err := base64.RawURLEncoding.DecodeString(key)
	// The decoder skips line breaks, so the length of the text counts too.
	return err == nil && len(secret) == 32 && len(key) == 43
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
