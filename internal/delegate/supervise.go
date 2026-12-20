package delegate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Options configure one supervised run.
type Options struct {
	Title   string
	Harness string
	Cwd     string
	Command []string

	Store    Store
	Config   Config
	Notifier Notifier // nil: no notifications

	// Echo, when set, also receives the (ANSI-stripped) output as it arrives.
	Echo io.Writer
	// Started is called once the run record exists and the child is running
	// (or failed to start), before Supervise waits.
	Started func(*Run)
	// Logf reports supervisor problems (a failed notification, a failed
	// write of run.json). Nil discards them.
	Logf func(format string, args ...any)

	// Heartbeat and Quiet override HeartbeatEvery and Config.Quiet() (tests).
	Heartbeat time.Duration
	Quiet     time.Duration
	// OutputGrace overrides DefaultOutputGrace (tests).
	OutputGrace time.Duration
}

// DefaultOutputGrace is how long to keep reading output after the command
// exits. A process it left behind (a build server, a test host) can hold the
// output pipe open indefinitely; past this the pipe is closed and the run is
// recorded with the command's own exit code.
const DefaultOutputGrace = 10 * time.Second

// activity is the writer both of the child's pipes feed: it strips ANSI
// sequences, appends to output.log, and remembers when output last arrived.
type activity struct {
	mu    sync.Mutex
	out   io.Writer
	bytes int64
	last  time.Time
}

func (a *activity) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bytes += int64(len(p))
	a.last = time.Now()
	return a.out.Write(p)
}

func (a *activity) snapshot() (int64, time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.bytes, a.last
}

// Supervise starts o.Command, records it under o.Store, and blocks until it
// exits or ctx is cancelled (then the child's process tree is killed). It
// returns the final run record; err is non-nil only when the run could not be
// recorded at all.
func Supervise(ctx context.Context, o Options) (*Run, error) {
	if len(o.Command) == 0 {
		return nil, errors.New("no command to run")
	}
	logf := o.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	heartbeat := o.Heartbeat
	if heartbeat <= 0 {
		heartbeat = HeartbeatEvery
	}
	quiet := o.Quiet
	if quiet == 0 {
		quiet = o.Config.Quiet()
	}
	cwd := o.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	title := o.Title
	if title == "" {
		title = strings.Join(o.Command, " ")
		if len(title) > 80 {
			title = title[:80]
		}
	}

	now := time.Now()
	r := &Run{
		ID:         NewID(now, title),
		Title:      title,
		Harness:    o.Harness,
		Machine:    o.Config.Machine,
		Cwd:        cwd,
		Command:    o.Command,
		Supervisor: os.Getpid(),
		Status:     StatusRunning,
		Started:    now,
		Heartbeat:  now,
		LastOutput: now,
	}
	if err := os.MkdirAll(o.Store.Dir(r.ID), 0o755); err != nil {
		return nil, err
	}
	logFile, err := os.OpenFile(o.Store.LogPath(r.ID), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()

	var sink io.Writer = logFile
	if o.Echo != nil {
		sink = io.MultiWriter(logFile, o.Echo)
	}
	act := &activity{out: &ansiStripper{w: sink}, last: now}

	cmd := exec.Command(o.Command[0], o.Command[1:]...)
	cmd.Dir = cwd
	cmd.Stdout = act
	cmd.Stderr = act
	cmd.WaitDelay = o.OutputGrace
	if cmd.WaitDelay <= 0 {
		cmd.WaitDelay = DefaultOutputGrace
	}
	prepareTree(cmd)

	notify := func(n Notice) {
		if o.Notifier == nil {
			return
		}
		n.Click = o.Config.RunURL(r.ID)
		nctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := o.Notifier.Notify(nctx, n); err != nil {
			logf("notification failed: %v", err)
		}
	}

	if err := cmd.Start(); err != nil {
		end := time.Now()
		code := -1
		r.Status, r.Ended, r.ExitCode, r.Error = StatusFailed, &end, &code, err.Error()
		fmt.Fprintf(act, "claude-delegate: could not start %q: %v\n", o.Command[0], err)
		if serr := o.Store.Save(r); serr != nil {
			return r, serr
		}
		if o.Started != nil {
			o.Started(r)
		}
		notify(finishNotice(r, o.Store))
		return r, nil
	}
	r.PID = cmd.Process.Pid
	if err := o.Store.Save(r); err != nil {
		_ = killTree(cmd)
		_ = cmd.Wait()
		return nil, err
	}
	if o.Started != nil {
		o.Started(r)
	}
	if o.Config.NotifyStart {
		go notify(Notice{
			Title:    "Started: " + r.Title,
			Body:     fmt.Sprintf("%s on %s\n%s", orDash(r.Harness), r.Machine, r.Cwd),
			Tags:     []string{"arrow_forward"},
			Priority: 2,
		})
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	cancelled := false
	var waitErr error
loop:
	for {
		select {
		case waitErr = <-done:
			break loop
		case <-ctx.Done():
			cancelled = true
			if err := killTree(cmd); err != nil {
				logf("could not stop the run: %v", err)
			}
			waitErr = <-done
			break loop
		case t := <-tick.C:
			bytes, last := act.snapshot()
			r.Heartbeat, r.Bytes, r.LastOutput = t, bytes, last
			if quiet > 0 {
				switch {
				case !r.Quiet && t.Sub(last) >= quiet:
					r.Quiet = true
					tail, _ := TailLines(o.Store.LogPath(r.ID), 6, 16<<10)
					go notify(Notice{
						Title:    fmt.Sprintf("Quiet %d min: %s", int(t.Sub(last).Minutes()), r.Title),
						Body:     clip(tail, 900),
						Tags:     []string{"hourglass"},
						Priority: 4,
					})
				case r.Quiet && t.Sub(last) < quiet:
					r.Quiet = false
				}
			}
			if err := o.Store.Save(r); err != nil {
				logf("could not update run.json: %v", err)
			}
		}
	}

	if errors.Is(waitErr, exec.ErrWaitDelay) {
		// The command exited; only a leftover process kept the pipe open.
		logf("output pipe still open %s after the command exited; closed it", cmd.WaitDelay)
		waitErr = nil
	}
	end := time.Now()
	bytes, last := act.snapshot()
	r.Ended, r.Heartbeat, r.Bytes, r.LastOutput, r.Quiet = &end, end, bytes, last, false
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	r.ExitCode = &code
	switch {
	case cancelled:
		r.Status = StatusCancelled
	case waitErr != nil || code != 0:
		r.Status = StatusFailed
		if waitErr != nil && code == -1 {
			r.Error = waitErr.Error()
		}
	default:
		r.Status = StatusSucceeded
	}
	if tail, err := readTail(o.Store.LogPath(r.ID), 64<<10); err == nil {
		r.Tokens = ParseTokens(r.Harness, tail)
	}
	if err := o.Store.Save(r); err != nil {
		return r, err
	}
	notify(finishNotice(r, o.Store))
	return r, nil
}

func finishNotice(r *Run, s Store) Notice {
	n := Notice{Tags: []string{"white_check_mark"}, Priority: 3}
	switch r.Status {
	case StatusSucceeded:
		n.Title = "Done: " + r.Title
	case StatusCancelled:
		n.Title = "Cancelled: " + r.Title
		n.Tags = []string{"stop_sign"}
	default:
		code := -1
		if r.ExitCode != nil {
			code = *r.ExitCode
		}
		n.Title = fmt.Sprintf("Failed (exit %d): %s", code, r.Title)
		n.Tags = []string{"x"}
		n.Priority = 4
	}
	head := fmt.Sprintf("%s on %s, %s", orDash(r.Harness), r.Machine, Duration(r.Ended.Sub(r.Started)))
	if r.Tokens != "" {
		head += ", tokens " + r.Tokens
	}
	tail, _ := TailLines(s.LogPath(r.ID), 8, 16<<10)
	n.Body = clip(head+"\n\n"+tail, 1500)
	return n
}

func readTail(path string, max int64) ([]byte, error) {
	b, _, err := readTailCut(path, max)
	return b, err
}

// readTailCut returns the last max bytes of a file and whether that cut off
// anything before them.
func readTailCut(path string, max int64) ([]byte, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	start := st.Size() - max
	if start < 0 {
		start = 0
	}
	buf := make([]byte, st.Size()-start)
	_, err = f.ReadAt(buf, start)
	if err == io.EOF {
		err = nil
	}
	return buf, start > 0, err
}

// Duration formats d as "42s", "12m 5s" or "1h 3m".
func Duration(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return "…" + s[i:]
}

func orDash(s string) string {
	if s == "" {
		return "command"
	}
	return s
}
