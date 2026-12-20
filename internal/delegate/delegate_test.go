package delegate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary doubles as the supervised child: when CLAUDE_DELEGATE_HELPER
// is set, TestMain acts out that mode instead of running tests.
func TestMain(m *testing.M) {
	switch os.Getenv("CLAUDE_DELEGATE_HELPER") {
	case "":
		os.Exit(m.Run())
	case "ok":
		fmt.Println("\x1b[1mhello\x1b[0m from the agent")
		fmt.Fprintln(os.Stderr, "a line on stderr")
		fmt.Println("qwen4 · high · context 1K · session in 17.8M (99% cached) out 100.7K · done")
		os.Exit(0)
	case "fail":
		fmt.Println("something broke")
		os.Exit(3)
	case "quiet":
		fmt.Println("working...")
		time.Sleep(1500 * time.Millisecond)
		fmt.Println("finished")
		os.Exit(0)
	case "hang":
		fmt.Println("about to hang")
		time.Sleep(time.Minute)
		os.Exit(0)
	case "orphan":
		// Leave a process behind that holds our stdout, as a build server would.
		c := exec.Command(os.Args[0], "-test.run=^$")
		c.Env = append(os.Environ(), "CLAUDE_DELEGATE_HELPER=linger")
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Start(); err != nil {
			fmt.Println("could not start orphan:", err)
			os.Exit(1)
		}
		fmt.Println("left a process behind")
		os.Exit(0)
	case "linger":
		time.Sleep(2 * time.Second)
		os.Exit(0)
	}
	os.Exit(99)
}

func helper(t *testing.T, mode string) []string {
	t.Helper()
	t.Setenv("CLAUDE_DELEGATE_HELPER", mode)
	return []string{os.Args[0], "-test.run=^$"}
}

type fakeNotifier struct {
	mu   sync.Mutex
	sent []Notice
}

func (f *fakeNotifier) Notify(_ context.Context, n Notice) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, n)
	return nil
}

func (f *fakeNotifier) titles() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, n := range f.sent {
		out = append(out, n.Title)
	}
	return out
}

func testStore(t *testing.T) Store { return Store{Root: t.TempDir()} }

func TestSuperviseSuccess(t *testing.T) {
	s := testStore(t)
	n := &fakeNotifier{}
	var started *Run
	r, err := Supervise(context.Background(), Options{
		Title: "Build #968", Harness: "freehand", Command: helper(t, "ok"),
		Store: s, Config: Config{Machine: "box", PublicURL: "https://box.example"}, Notifier: n,
		Started: func(r *Run) { started = r },
	})
	if err != nil {
		t.Fatal(err)
	}
	if started == nil || started.PID == 0 {
		t.Fatalf("Started not called with a running child: %+v", started)
	}
	if r.Status != StatusSucceeded || *r.ExitCode != 0 {
		t.Fatalf("status %s exit %v", r.Status, *r.ExitCode)
	}
	if r.Tokens != "in 17.8M (99% cached) out 100.7K" {
		t.Errorf("tokens = %q", r.Tokens)
	}
	log, _ := os.ReadFile(s.LogPath(r.ID))
	if strings.Contains(string(log), "\x1b") {
		t.Errorf("log still has escape sequences: %q", log)
	}
	if !strings.Contains(string(log), "hello from the agent") || !strings.Contains(string(log), "a line on stderr") {
		t.Errorf("log misses output: %q", log)
	}
	saved, err := s.Load(r.ID)
	if err != nil || saved.Status != StatusSucceeded || saved.Ended == nil {
		t.Fatalf("saved run: %+v %v", saved, err)
	}
	got := n.titles()
	if len(got) != 1 || got[0] != "Done: Build #968" {
		t.Fatalf("notifications = %v (start is off by default)", got)
	}
	if n.sent[0].Click != "https://box.example/#/run/"+r.ID {
		t.Errorf("click = %q", n.sent[0].Click)
	}
	if !strings.Contains(n.sent[0].Body, "tokens in 17.8M") {
		t.Errorf("finish body lacks tokens: %q", n.sent[0].Body)
	}
}

func TestSuperviseFailure(t *testing.T) {
	s := testStore(t)
	n := &fakeNotifier{}
	r, err := Supervise(context.Background(), Options{
		Title: "t", Command: helper(t, "fail"), Store: s, Config: Config{Machine: "m"}, Notifier: n,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != StatusFailed || *r.ExitCode != 3 {
		t.Fatalf("status %s exit %d", r.Status, *r.ExitCode)
	}
	if got := n.titles(); len(got) != 1 || got[0] != "Failed (exit 3): t" {
		t.Fatalf("notifications = %v", got)
	}
}

func TestSuperviseCannotStart(t *testing.T) {
	s := testStore(t)
	r, err := Supervise(context.Background(), Options{
		Title: "t", Command: []string{filepath.Join(t.TempDir(), "no-such-program")}, Store: s,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != StatusFailed || r.Error == "" {
		t.Fatalf("got %+v", r)
	}
	if _, err := s.Load(r.ID); err != nil {
		t.Fatal(err)
	}
}

func TestSuperviseQuietNotice(t *testing.T) {
	s := testStore(t)
	n := &fakeNotifier{}
	r, err := Supervise(context.Background(), Options{
		Title: "slow", Command: helper(t, "quiet"), Store: s, Config: Config{Machine: "m"}, Notifier: n,
		Heartbeat: 50 * time.Millisecond, Quiet: 400 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != StatusSucceeded {
		t.Fatalf("status %s", r.Status)
	}
	var quiet int
	for _, title := range n.titles() {
		if strings.HasPrefix(title, "Quiet ") {
			quiet++
		}
	}
	if quiet != 1 {
		t.Fatalf("want exactly one quiet notice, got %v", n.titles())
	}
}

func TestSuperviseLeftoverProcessDoesNotHoldTheRun(t *testing.T) {
	s := testStore(t)
	start := time.Now()
	r, err := Supervise(context.Background(), Options{
		Title: "orphan", Command: helper(t, "orphan"), Store: s, OutputGrace: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("waited %s for the leftover process", took)
	}
	if r.Status != StatusSucceeded || *r.ExitCode != 0 {
		t.Fatalf("status %s exit %d error %q", r.Status, *r.ExitCode, r.Error)
	}
	log, _ := os.ReadFile(s.LogPath(r.ID))
	if !strings.Contains(string(log), "left a process behind") {
		t.Fatalf("log = %q", log)
	}
}

func TestSuperviseCancel(t *testing.T) {
	s := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	startedAt := time.Now()
	var r *Run
	done := make(chan struct{})
	go func() {
		defer close(done)
		r, _ = Supervise(ctx, Options{
			Title: "hang", Command: helper(t, "hang"), Store: s,
			Started: func(*Run) { time.AfterFunc(300*time.Millisecond, cancel) },
		})
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("cancel did not stop the child")
	}
	if r == nil || r.Status != StatusCancelled {
		t.Fatalf("got %+v", r)
	}
	if time.Since(startedAt) > 15*time.Second {
		t.Fatalf("took %s", time.Since(startedAt))
	}
}

func TestAnsiStripperAcrossWrites(t *testing.T) {
	var buf bytes.Buffer
	a := &ansiStripper{w: &buf}
	for _, part := range []string{"a\x1b", "[3", "1mred\x1b[0", "m b \x1b]0;title\x07c\x1b]8;;x\x1b\\d"} {
		if _, err := a.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if got := buf.String(); got != "ared b cd" {
		t.Fatalf("got %q", got)
	}
}

func TestParseTokensUsesLastFooter(t *testing.T) {
	out := "x · session in 1.0M (90% cached) out 1K · done\n...\ny · session in 5.0M (99% cached) out 69.4K · done\n"
	if got := ParseTokens("freehand", []byte(out)); got != "in 5.0M (99% cached) out 69.4K" {
		t.Fatalf("got %q", got)
	}
	if got := ParseTokens("opencode", []byte("nothing here")); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestTailLines(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	var b strings.Builder
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&b, "line %d\r\n", i)
	}
	os.WriteFile(p, []byte(b.String()), 0o644)
	got, err := TailLines(p, 3, 1<<20)
	if err != nil || got != "line 98\nline 99\nline 100" {
		t.Fatalf("got %q %v", got, err)
	}
	// A byte cap that cuts mid-line drops the partial first line.
	got, _ = TailLines(p, 50, 20)
	if strings.Contains(got, "ine 97") && !strings.HasPrefix(got, "line ") {
		t.Fatalf("partial line kept: %q", got)
	}
}

func TestStoreListResolveAndLost(t *testing.T) {
	s := testStore(t)
	now := time.Now()
	old := &Run{ID: NewID(now.Add(-time.Hour), "old one"), Title: "old one", Status: StatusSucceeded, Started: now.Add(-time.Hour)}
	newer := &Run{ID: NewID(now.Add(-time.Minute), "newer"), Title: "newer", Status: StatusFailed, Started: now.Add(-time.Minute)}
	live := &Run{ID: NewID(now.Add(-2*time.Hour), "live"), Title: "live", Status: StatusRunning, Started: now.Add(-2 * time.Hour), Heartbeat: now}
	lost := &Run{ID: NewID(now.Add(-3*time.Hour), "lost"), Title: "lost", Status: StatusRunning, Started: now.Add(-3 * time.Hour), Heartbeat: now.Add(-time.Hour)}
	for _, r := range []*Run{old, newer, live, lost} {
		if !ValidID(r.ID) {
			t.Fatalf("NewID made invalid id %q", r.ID)
		}
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(s.Root, "runs", "not-a-run"), 0o755)
	runs, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, r := range runs {
		order = append(order, r.Title+":"+r.Effective(now))
	}
	want := "live:running newer:failed old one:succeeded lost:lost"
	if strings.Join(order, " ") != want {
		t.Fatalf("order = %v, want %s", order, want)
	}
	if r, err := s.Resolve(live.ID[len(live.ID)-4:]); err != nil || r.ID != live.ID {
		t.Fatalf("resolve by suffix: %v %v", r, err)
	}
	if _, err := s.Resolve("2"); err == nil {
		t.Fatal("ambiguous prefix should fail")
	}
}

func TestValidIDRejectsPaths(t *testing.T) {
	for _, id := range []string{"..", "../x", "20261218-182538-a/../../b", "20261218-182538-A", "x"} {
		if ValidID(id) {
			t.Errorf("ValidID(%q) = true", id)
		}
	}
	if !ValidID(NewID(time.Now(), "Fix #968: PDF reader!")) {
		t.Error("NewID result not valid")
	}
	if !ValidID(NewID(time.Now(), "")) {
		t.Error("NewID with empty title not valid")
	}
}

func finishedRun(t *testing.T, s Store, title, log string) *Run {
	t.Helper()
	now := time.Now()
	code := 0
	r := &Run{ID: NewID(now, title), Title: title, Machine: "box", Status: StatusSucceeded,
		Started: now.Add(-time.Minute), Ended: &now, ExitCode: &code, Heartbeat: now}
	if err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.LogPath(r.ID), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestServerRunsLogAndPeers(t *testing.T) {
	peerStore := testStore(t)
	peerRun := finishedRun(t, peerStore, "on the peer", "peer log\n")
	peer := httptest.NewServer((&Server{Store: peerStore, Config: Config{Machine: "peer"}}).Handler())
	defer peer.Close()

	s := testStore(t)
	local := finishedRun(t, s, "local", "hello\nworld\n")
	srv := httptest.NewServer((&Server{Store: s, Config: Config{Machine: "box",
		Peers: []string{peer.URL + "/", "http://127.0.0.1:1"}}}).Handler())
	defer srv.Close()

	var body struct {
		Runs []struct {
			ID, Base, State string
		}
		Errors map[string]string
	}
	getJSON(t, srv.URL+"/api/runs?peers=1", &body)
	if len(body.Runs) != 2 {
		t.Fatalf("runs = %+v", body.Runs)
	}
	bases := map[string]string{}
	for _, r := range body.Runs {
		bases[r.ID] = r.Base
	}
	if bases[local.ID] != "" || bases[peerRun.ID] != peer.URL {
		t.Fatalf("bases = %v", bases)
	}
	if len(body.Errors) != 1 {
		t.Fatalf("unreachable peer not reported: %v", body.Errors)
	}

	if got := getText(t, srv.URL+"/api/runs/"+local.ID+"/log"); got != "hello\nworld\n" {
		t.Fatalf("log = %q", got)
	}
	resp, _ := http.Get(srv.URL + "/api/runs/..%2f..%2fetc/log")
	if resp.StatusCode == http.StatusOK {
		t.Fatal("traversal id accepted")
	}
	resp.Body.Close()
	if !strings.Contains(getText(t, srv.URL+"/"), "Delegated runs") {
		t.Fatal("page not served")
	}
}

func TestServerStreamFinishedRun(t *testing.T) {
	s := testStore(t)
	r := finishedRun(t, s, "done", "first\nsecond ünïcode\n")
	srv := httptest.NewServer((&Server{Store: s, Config: Config{Machine: "box"}, Poll: 20 * time.Millisecond}).Handler())
	defer srv.Close()
	got := getText(t, srv.URL+"/api/runs/"+r.ID+"/stream")
	var text strings.Builder
	var events []string
	for _, block := range strings.Split(got, "\n\n") {
		var ev, data string
		for _, line := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				ev = v
			}
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				data = v
			}
		}
		if ev == "" {
			continue
		}
		events = append(events, ev)
		if ev == "chunk" {
			var s string
			json.Unmarshal([]byte(data), &s)
			text.WriteString(s)
		}
	}
	if text.String() != "first\nsecond ünïcode\n" {
		t.Fatalf("streamed text = %q (events %v)", text.String(), events)
	}
	if events[len(events)-1] != "end" {
		t.Fatalf("events = %v", events)
	}
}

func TestServerStreamFollowsGrowth(t *testing.T) {
	s := testStore(t)
	now := time.Now()
	r := &Run{ID: NewID(now, "live"), Title: "live", Status: StatusRunning, Started: now, Heartbeat: now}
	s.Save(r)
	os.WriteFile(s.LogPath(r.ID), []byte("one\n"), 0o644)
	srv := httptest.NewServer((&Server{Store: s, Poll: 20 * time.Millisecond}).Handler())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/runs/" + r.ID + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	go func() {
		time.Sleep(150 * time.Millisecond)
		f, _ := os.OpenFile(s.LogPath(r.ID), os.O_APPEND|os.O_WRONLY, 0)
		f.WriteString("two\n")
		f.Close()
		time.Sleep(150 * time.Millisecond)
		end := time.Now()
		code := 0
		r.Status, r.Ended, r.ExitCode = StatusSucceeded, &end, &code
		s.Save(r)
	}()
	all, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(all), `"one\n"`) || !strings.Contains(string(all), `"two\n"`) || !strings.Contains(string(all), "event: end") {
		t.Fatalf("stream = %s", all)
	}
}

func TestReadFromKeepsUTF8Whole(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	os.WriteFile(p, []byte("ab€"), 0o644) // € is 3 bytes
	b, next, err := readFrom(p, 0, 4)     // would cut € after its first byte
	if err != nil || string(b) != "ab" || next != 2 {
		t.Fatalf("got %q %d %v", b, next, err)
	}
	b, next, _ = readFrom(p, next, 4)
	if string(b) != "€" || next != 5 {
		t.Fatalf("got %q %d", b, next)
	}
}

func TestNtfyNotify(t *testing.T) {
	var got *http.Request
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}))
	defer srv.Close()
	n := NewNotifier(NtfyConfig{URL: srv.URL + "/", Topic: "runs", Token: "tk"})
	err := n.Notify(context.Background(), Notice{Title: "Done: fix — PDF", Body: "ok", Tags: []string{"x"}, Priority: 4, Click: "https://v/#/run/1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/runs" || body != "ok" || got.Header.Get("Authorization") != "Bearer tk" ||
		got.Header.Get("Priority") != "4" || got.Header.Get("Click") != "https://v/#/run/1" {
		t.Fatalf("request %s %v body %q", got.URL.Path, got.Header, body)
	}
	if title := got.Header.Get("Title"); !strings.HasPrefix(title, "=?utf-8?b?") {
		t.Fatalf("non-ASCII title not encoded: %q", title)
	}
	if NewNotifier(NtfyConfig{URL: srv.URL}) != nil {
		t.Fatal("notifier without topic should be nil")
	}
}

func getJSON(t *testing.T, url string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(getText(t, url)), v); err != nil {
		t.Fatal(err)
	}
}

func getText(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: %s %s", url, resp.Status, b)
	}
	return string(b)
}
