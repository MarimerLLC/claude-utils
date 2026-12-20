package delegate

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

// Server serves runs read-only: a page, a JSON list, each run's log, and a
// server-sent-events stream that follows a log while its run is going.
// It has no authentication; bind it to loopback and put it behind something
// that does (e.g. `tailscale serve`, which only the tailnet can reach).
type Server struct {
	Store  Store
	Config Config
	// Poll is how often a stream checks the log for growth (default 700ms).
	Poll   time.Duration
	client *http.Client
}

// Handler returns the HTTP routes.
func (s *Server) Handler() http.Handler {
	if s.Poll <= 0 {
		s.Poll = 700 * time.Millisecond
	}
	s.client = &http.Client{Timeout: 4 * time.Second}
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServer(http.FS(static)))
	mux.HandleFunc("GET /api/info", s.info)
	mux.HandleFunc("GET /api/runs", s.runs)
	mux.HandleFunc("GET /api/runs/{id}", s.run)
	mux.HandleFunc("GET /api/runs/{id}/log", s.log)
	mux.HandleFunc("GET /api/runs/{id}/stream", s.stream)
	return headers(mux)
}

func headers(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'")
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// view is a run as the API returns it: the record plus derived fields.
type view struct {
	*Run
	State     string  `json:"state"`
	QuietSecs float64 `json:"quiet_secs"`
	Secs      float64 `json:"secs"`
}

func newView(r *Run, now time.Time) view {
	end := now
	if r.Ended != nil {
		end = *r.Ended
	}
	v := view{Run: r, State: r.Effective(now), Secs: end.Sub(r.Started).Seconds()}
	if v.State == StatusRunning {
		v.QuietSecs = now.Sub(r.LastOutput).Seconds()
	}
	return v
}

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"machine": s.Config.Machine, "peers": s.Config.Peers})
}

// runs lists this machine's runs; with ?peers=1 it adds each peer's own list,
// each run tagged with the peer's base URL. An unreachable peer is reported,
// not fatal.
func (s *Server) runs(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	local, err := s.Store.List()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := struct {
		Machine string            `json:"machine"`
		Runs    []view            `json:"runs"`
		Errors  map[string]string `json:"errors,omitempty"`
	}{Machine: s.Config.Machine, Runs: []view{}}
	all := append([]*Run(nil), local...)
	if r.URL.Query().Get("peers") == "1" && len(s.Config.Peers) > 0 {
		peerRuns, errs := s.fetchPeers(r.Context())
		all = append(all, peerRuns...)
		if len(errs) > 0 {
			out.Errors = errs
		}
	}
	SortRuns(all, now)
	if n, _ := strconv.Atoi(r.URL.Query().Get("limit")); n > 0 && len(all) > n {
		all = all[:n]
	}
	for _, run := range all {
		out.Runs = append(out.Runs, newView(run, now))
	}
	writeJSON(w, out)
}

func (s *Server) fetchPeers(ctx context.Context) ([]*Run, map[string]string) {
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		runs []*Run
		errs = map[string]string{}
	)
	for _, base := range s.Config.Peers {
		base = strings.TrimRight(base, "/")
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := s.fetchPeer(ctx, base)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs[base] = err.Error()
				return
			}
			runs = append(runs, got...)
		}()
	}
	wg.Wait()
	return runs, errs
}

func (s *Server) fetchPeer(ctx context.Context, base string) ([]*Run, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/runs?limit=50", nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s", resp.Status)
	}
	var body struct {
		Runs []*Run `json:"runs"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body); err != nil {
		return nil, err
	}
	for _, r := range body.Runs {
		r.Base = base
	}
	return body.Runs, nil
}

func (s *Server) load(w http.ResponseWriter, r *http.Request) (*Run, bool) {
	id := r.PathValue("id")
	if !ValidID(id) {
		http.Error(w, "invalid run id", http.StatusBadRequest)
		return nil, false
	}
	run, err := s.Store.Load(id)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return nil, false
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return nil, false
	}
	return run, true
}

func (s *Server) run(w http.ResponseWriter, r *http.Request) {
	if run, ok := s.load(w, r); ok {
		writeJSON(w, newView(run, time.Now()))
	}
}

// log returns the whole log as text/plain.
func (s *Server) log(w http.ResponseWriter, r *http.Request) {
	run, ok := s.load(w, r)
	if !ok {
		return
	}
	f, err := os.Open(s.Store.LogPath(run.ID))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, f)
}

// streamBacklog is how much of an existing log a new stream starts with.
const streamBacklog = 256 << 10

// stream sends the log as server-sent events: "chunk" events carry text
// (JSON-encoded strings, so newlines survive), "status" events carry the run,
// and "end" closes a finished run's stream. ?from=<byte offset> resumes.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	run, ok := s.load(w, r)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")

	path := s.Store.LogPath(run.ID)
	var offset int64 = -1
	if v := r.URL.Query().Get("from"); v != "" {
		offset, _ = strconv.ParseInt(v, 10, 64)
	} else if v := r.Header.Get("Last-Event-ID"); v != "" {
		offset, _ = strconv.ParseInt(v, 10, 64)
	}
	if offset < 0 {
		offset = 0
		if st, err := os.Stat(path); err == nil && st.Size() > streamBacklog {
			offset = st.Size() - streamBacklog
			// Start at a line boundary, not in the middle of a line or character.
			if b, _, err := readFrom(path, offset, 8<<10); err == nil {
				if i := strings.IndexByte(string(b), '\n'); i >= 0 {
					offset += int64(i + 1)
				}
			}
			fmt.Fprintf(w, "event: skipped\ndata: %d\n\n", offset)
		}
	}

	send := func(event string, id int64, v any) bool {
		data, _ := json.Marshal(v)
		if id >= 0 {
			fmt.Fprintf(w, "id: %d\n", id)
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	lastStatus := ""
	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()
	poll := time.NewTicker(s.Poll)
	defer poll.Stop()
	for {
		chunk, next, err := readFrom(path, offset, 64<<10)
		if err == nil && len(chunk) > 0 {
			offset = next
			if !send("chunk", offset, string(chunk)) {
				return
			}
			continue // drain a big backlog before sleeping
		}
		if cur, err := s.Store.Load(run.ID); err == nil {
			run = cur
		}
		v := newView(run, time.Now())
		key := fmt.Sprintf("%s/%v/%d", v.State, v.Quiet, int(v.QuietSecs)/30)
		if key != lastStatus {
			lastStatus = key
			if !send("status", -1, v) {
				return
			}
		}
		if v.State != StatusRunning {
			// One more read: output written just before the run ended.
			if chunk, next, err := readFrom(path, offset, 1<<20); err == nil && len(chunk) > 0 {
				offset = next
				send("chunk", offset, string(chunk))
			}
			send("end", -1, v.State)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-poll.C:
		}
	}
}

// readFrom returns up to max bytes from offset, ending at a UTF-8 boundary
// so a multi-byte character is never split between two events.
func readFrom(path string, offset int64, max int) ([]byte, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, offset, err
	}
	defer f.Close()
	buf := make([]byte, max)
	n, err := f.ReadAt(buf, offset)
	if err != nil && err != io.EOF {
		return nil, offset, err
	}
	buf = buf[:n]
	// Drop a trailing incomplete UTF-8 sequence; it is sent next time.
	cut := len(buf)
	for i := len(buf) - 1; i >= 0 && i >= len(buf)-4; i-- {
		c := buf[i]
		if c < 0x80 {
			break
		}
		if c >= 0xC0 { // lead byte: is its sequence complete?
			need := 2
			if c >= 0xF0 {
				need = 4
			} else if c >= 0xE0 {
				need = 3
			}
			if len(buf)-i < need {
				cut = i
			}
			break
		}
	}
	buf = buf[:cut]
	return buf, offset + int64(len(buf)), nil
}
