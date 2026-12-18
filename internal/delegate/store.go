// Package delegate supervises coding-agent runs (OpenCode, Freehand, or any
// other command) that Claude Code hands work to, records their output and
// status on disk, and serves them read-only over HTTP so a person can watch
// them from another device.
package delegate

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Run statuses. StatusLost is never written to disk: it is derived when a run
// still says "running" but its supervisor has stopped writing heartbeats.
const (
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
	StatusLost      = "lost"
)

// HeartbeatEvery is how often a supervisor rewrites run.json while the child
// runs. LostAfter is how stale that heartbeat may get before a reader treats
// the run as lost (supervisor killed, machine rebooted).
const (
	HeartbeatEvery = 15 * time.Second
	LostAfter      = 2 * time.Minute
)

// Run is one supervised agent run, stored as <home>/runs/<id>/run.json next to
// the combined output in output.log.
type Run struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	Harness    string     `json:"harness,omitempty"`
	Machine    string     `json:"machine"`
	Cwd        string     `json:"cwd"`
	Command    []string   `json:"command"`
	PID        int        `json:"pid,omitempty"`
	Supervisor int        `json:"supervisor_pid"`
	Status     string     `json:"status"`
	Started    time.Time  `json:"started"`
	Ended      *time.Time `json:"ended,omitempty"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	Heartbeat  time.Time  `json:"heartbeat"`
	LastOutput time.Time  `json:"last_output"`
	Bytes      int64      `json:"bytes"`
	Quiet      bool       `json:"quiet,omitempty"`
	Tokens     string     `json:"tokens,omitempty"`
	Error      string     `json:"error,omitempty"`

	// Base is filled in only by the server when it merges a peer's runs, so
	// the page can link to the machine that holds the log.
	Base string `json:"base,omitempty"`
}

// Effective returns the status a reader should show: StatusLost for a run
// whose supervisor stopped heartbeating, otherwise the stored status.
func (r *Run) Effective(now time.Time) string {
	if r.Status == StatusRunning && now.Sub(r.Heartbeat) > LostAfter {
		return StatusLost
	}
	return r.Status
}

// Store is the on-disk home of runs: <root>/runs/<id>/.
type Store struct {
	Root string
}

// DefaultRoot is ~/.claude-delegate, or $CLAUDE_DELEGATE_HOME when set.
func DefaultRoot() (string, error) {
	if v := os.Getenv("CLAUDE_DELEGATE_HOME"); v != "" {
		return v, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude-delegate"), nil
}

var idPattern = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-z-]{1,48}$`)

// ValidID reports whether id has the shape NewID produces, so a value taken
// from a URL can never name a path outside the runs folder.
func ValidID(id string) bool { return idPattern.MatchString(id) }

var slugStrip = regexp.MustCompile(`[^a-z0-9]+`)

// NewID returns <UTC yyyymmdd-hhmmss>-<slug of title>-<4 hex>.
func NewID(now time.Time, title string) string {
	slug := strings.Trim(slugStrip.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(slug) > 32 {
		slug = strings.TrimRight(slug[:32], "-")
	}
	var b [2]byte
	_, _ = rand.Read(b[:])
	suffix := hex.EncodeToString(b[:])
	if slug == "" {
		return now.UTC().Format("20060102-150405") + "-" + suffix
	}
	return now.UTC().Format("20060102-150405") + "-" + slug + "-" + suffix
}

// Dir is the folder of one run.
func (s Store) Dir(id string) string { return filepath.Join(s.Root, "runs", id) }

// LogPath is the combined output of one run.
func (s Store) LogPath(id string) string { return filepath.Join(s.Dir(id), "output.log") }

func (s Store) runPath(id string) string { return filepath.Join(s.Dir(id), "run.json") }

// Save writes run.json atomically (temp file + rename).
func (s Store) Save(r *Run) error {
	if err := os.MkdirAll(s.Dir(r.ID), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.runPath(r.ID) + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.runPath(r.ID))
}

// Load reads one run.
func (s Store) Load(id string) (*Run, error) {
	if !ValidID(id) {
		return nil, fmt.Errorf("invalid run id %q", id)
	}
	data, err := os.ReadFile(s.runPath(id))
	if err != nil {
		return nil, err
	}
	var r Run
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", s.runPath(id), err)
	}
	return &r, nil
}

// List returns every readable run, running ones first, then newest first.
func (s Store) List() ([]*Run, error) {
	entries, err := os.ReadDir(filepath.Join(s.Root, "runs"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var runs []*Run
	for _, e := range entries {
		if !e.IsDir() || !ValidID(e.Name()) {
			continue
		}
		r, err := s.Load(e.Name())
		if err != nil {
			continue // half-written or foreign folder: skip, don't fail the list
		}
		runs = append(runs, r)
	}
	SortRuns(runs, now)
	return runs, nil
}

// SortRuns orders running runs first, then by start time, newest first.
func SortRuns(runs []*Run, now time.Time) {
	sort.SliceStable(runs, func(i, j int) bool {
		ri := runs[i].Effective(now) == StatusRunning
		rj := runs[j].Effective(now) == StatusRunning
		if ri != rj {
			return ri
		}
		return runs[i].Started.After(runs[j].Started)
	})
}

// Resolve finds a run by full id or by a unique prefix or suffix, so the CLI
// can take "a1b2" instead of the whole id.
func (s Store) Resolve(key string) (*Run, error) {
	if ValidID(key) {
		if r, err := s.Load(key); err == nil {
			return r, nil
		}
	}
	runs, err := s.List()
	if err != nil {
		return nil, err
	}
	var hits []*Run
	for _, r := range runs {
		if strings.HasPrefix(r.ID, key) || strings.HasSuffix(r.ID, key) {
			hits = append(hits, r)
		}
	}
	switch len(hits) {
	case 0:
		return nil, fmt.Errorf("no run matches %q", key)
	case 1:
		return hits[0], nil
	default:
		return nil, fmt.Errorf("%q matches %d runs; give more of the id", key, len(hits))
	}
}
