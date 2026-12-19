package delegate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Config is <home>/config.json. Every field is optional.
type Config struct {
	// Machine names this PC in run records and notifications (default: hostname).
	Machine string `json:"machine,omitempty"`
	// PublicURL is where this machine's viewer is reachable from other devices,
	// e.g. https://<host>.<tailnet>.ts.net:7788. Used for notification links.
	PublicURL string `json:"public_url,omitempty"`
	// Peers are other machines' viewer URLs whose runs the page lists too.
	Peers []string `json:"peers,omitempty"`
	// QuietMinutes is how long a run may print nothing before a "quiet"
	// notification goes out (default 10; negative turns it off).
	QuietMinutes int `json:"quiet_minutes,omitempty"`
	// NotifyStart also notifies when a run starts (finish and quiet always do).
	NotifyStart bool `json:"notify_start,omitempty"`
	// Ntfy sends start/finish/quiet notifications when URL and Topic are set.
	Ntfy NtfyConfig `json:"ntfy,omitempty"`
}

// NtfyConfig points at an ntfy server. The token may also come from the
// environment variable CLAUDE_DELEGATE_NTFY_TOKEN, which wins over the file.
type NtfyConfig struct {
	URL   string `json:"url,omitempty"`
	Topic string `json:"topic,omitempty"`
	Token string `json:"token,omitempty"`
}

// LoadConfig reads <root>/config.json; a missing file is an empty config.
func LoadConfig(root string) (Config, error) {
	var c Config
	data, err := os.ReadFile(filepath.Join(root, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return c.withDefaults(), nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, err
	}
	return c.withDefaults(), nil
}

func (c Config) withDefaults() Config {
	if c.Machine == "" {
		if h, err := os.Hostname(); err == nil {
			c.Machine = strings.ToLower(h)
		}
	}
	if c.QuietMinutes == 0 {
		c.QuietMinutes = 10
	}
	if v := os.Getenv("CLAUDE_DELEGATE_NTFY_TOKEN"); v != "" {
		c.Ntfy.Token = v
	}
	c.PublicURL = strings.TrimRight(c.PublicURL, "/")
	return c
}

// Quiet is the quiet threshold, or 0 when quiet notifications are off.
func (c Config) Quiet() time.Duration {
	if c.QuietMinutes < 0 {
		return 0
	}
	return time.Duration(c.QuietMinutes) * time.Minute
}

// RunURL is the viewer link for one run, or "" without a PublicURL.
func (c Config) RunURL(id string) string {
	if c.PublicURL == "" {
		return ""
	}
	return c.PublicURL + "/#/run/" + id
}
