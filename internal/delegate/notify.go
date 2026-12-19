package delegate

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

// Notifier sends one push message. Implementations must not block for long:
// a slow notification must never hold up the run it reports on.
type Notifier interface {
	Notify(ctx context.Context, n Notice) error
}

// Notice is a push message about a run.
type Notice struct {
	Title    string
	Body     string
	Tags     []string // ntfy emoji shortcodes, e.g. "hourglass"
	Priority int      // 1..5, 0 = server default
	Click    string   // link opened when the notification is tapped
}

// Ntfy publishes to an ntfy server (https://ntfy.sh or self-hosted).
type Ntfy struct {
	cfg    NtfyConfig
	client *http.Client
}

// NewNotifier returns an ntfy notifier, or nil when ntfy is not configured.
func NewNotifier(c NtfyConfig) Notifier {
	if c.URL == "" || c.Topic == "" {
		return nil
	}
	return &Ntfy{cfg: c, client: &http.Client{Timeout: 10 * time.Second}}
}

// Notify posts the message body to <url>/<topic> with ntfy's headers.
func (n *Ntfy) Notify(ctx context.Context, msg Notice) error {
	url := strings.TrimRight(n.cfg.URL, "/") + "/" + n.cfg.Topic
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(msg.Body))
	if err != nil {
		return err
	}
	// ntfy reads headers as Latin-1 unless told otherwise; titles carry
	// em dashes and the like, so send them RFC 2047 encoded.
	req.Header.Set("Title", headerSafe(msg.Title))
	if len(msg.Tags) > 0 {
		req.Header.Set("Tags", strings.Join(msg.Tags, ","))
	}
	if msg.Priority > 0 {
		req.Header.Set("Priority", fmt.Sprint(msg.Priority))
	}
	if msg.Click != "" {
		req.Header.Set("Click", msg.Click)
	}
	if n.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+n.cfg.Token)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("ntfy %s: %s %s", url, resp.Status, strings.TrimSpace(string(b)))
	}
	return nil
}

// headerSafe returns s as-is when it is plain ASCII, otherwise as an RFC 2047
// UTF-8 base64 encoded word, which ntfy decodes.
func headerSafe(s string) string {
	return mime.BEncoding.Encode("utf-8", s)
}
