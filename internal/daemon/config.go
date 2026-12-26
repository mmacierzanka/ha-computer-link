package daemon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
)

const (
	defaultDelay     = 15
	minDelay         = 5
	maxDelay         = 600
	settingsFileName = "settings.json"
)

type settings struct {
	ShutdownDelaySeconds int `json:"shutdown_delay_seconds"`
	unlockSettings
}

// extraSettings are stored in settings.json so that downgrading to 0.6.0 keeps working.
type extraSettings struct {
	RestartDelaySeconds     int  `json:"restart_delay_seconds"`
	RestartIntoDelaySeconds int  `json:"restart_into_delay_seconds"`
	AllowNotifications      bool `json:"allow_notifications"`
}

func defaultExtraSettings(shutdownDelay int) extraSettings {
	return extraSettings{
		RestartDelaySeconds:     shutdownDelay,
		RestartIntoDelaySeconds: shutdownDelay,
		AllowNotifications:      true,
	}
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

// withPairing returns c paired with ha, or not paired for nil. Unlocking stays allowed only for the
// address that the administrator has allowed it for.
func (c config) withPairing(ha *pairing) config {
	if ha == nil || c.HomeAssistant == nil || ha.URL != c.HomeAssistant.URL {
		c.unlockSettings = unlockSettings{}
	}
	c.HomeAssistant = ha
	return c
}

func (c config) save(path string) error { return saveFile(path, c) }

// loadExtraSettings returns defaults when settings.json is missing or can't be trusted.
// Unknown fields are ignored so that a later downgrade keeps working.
func loadExtraSettings(path string, shutdownDelay int) (extraSettings, bool) {
	s, exists, err := readExtraSettings(path, shutdownDelay)
	if err != nil {
		log.Printf("using default additional settings: %v", err)
		return defaultExtraSettings(shutdownDelay), false
	}
	return s, exists
}

func readExtraSettings(path string, shutdownDelay int) (s extraSettings, exists bool, err error) {
	s = defaultExtraSettings(shutdownDelay)
	var data []byte
	if err = checkExtraFile(path); err == nil {
		data, err = os.ReadFile(path)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return s, false, nil
	}
	if err != nil {
		return s, false, err
	}
	var raw map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&raw); err != nil {
		return s, false, fmt.Errorf("%s is corrupt: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF || raw == nil {
		return s, false, fmt.Errorf("%s is corrupt: expected a single JSON object", path)
	}
	if v, ok := raw["restart_delay_seconds"]; ok {
		if err := decodeStrict(v, &s.RestartDelaySeconds); err != nil {
			return s, false, fmt.Errorf("%s is corrupt: restart_delay_seconds: %w", path, err)
		}
	}
	if v, ok := raw["restart_into_delay_seconds"]; ok {
		if err := decodeStrict(v, &s.RestartIntoDelaySeconds); err != nil {
			return s, false, fmt.Errorf("%s is corrupt: restart_into_delay_seconds: %w", path, err)
		}
	}
	if v, ok := raw["allow_notifications"]; ok {
		if err := decodeStrict(v, &s.AllowNotifications); err != nil {
			return s, false, fmt.Errorf("%s is corrupt: allow_notifications: %w", path, err)
		}
	}
	if !validDelay(s.RestartDelaySeconds) {
		return s, false, fmt.Errorf("%s is corrupt: restart_delay_seconds %d is outside %d-%d", path, s.RestartDelaySeconds, minDelay, maxDelay)
	}
	if !validDelay(s.RestartIntoDelaySeconds) {
		return s, false, fmt.Errorf("%s is corrupt: restart_into_delay_seconds %d is outside %d-%d", path, s.RestartIntoDelaySeconds, minDelay, maxDelay)
	}
	return s, true, nil
}

// saveFile replaces the file with v as JSON that no other user can read.
func saveFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := createPrivate(tmp)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return replaceFile(tmp, path)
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
