// Command claude-delegate supervises coding-agent runs that Claude Code hands
// work to (OpenCode, Freehand, or any command), keeps their output on disk,
// pushes start/finish/quiet notifications, and serves the runs read-only so
// they can be watched from another device.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/MarimerLLC/claude-utils/internal/delegate"
	"github.com/MarimerLLC/claude-utils/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var code int
	switch os.Args[1] {
	case "run":
		code = runRun(os.Args[2:])
	case "serve":
		code = runServe(os.Args[2:])
	case "list", "ls":
		code = runList(os.Args[2:])
	case "show":
		code = runShow(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Println(version.Strings("claude-delegate"))
	case "help", "--help", "-h":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s\n\n", os.Args[1])
		usage()
		code = 2
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprintln(os.Stderr, `claude-delegate — supervise and watch delegated coding-agent runs

Usage:
  claude-delegate run [flags] -- <command> [args...]
      Run a command (e.g. opencode run ..., freehand -p ..., wsl.exe ...) and
      record it. Output goes to the run's log, not to stdout, unless --echo;
      stdout gets one start line and, at the end, the status and the last
      lines of output. Exits with the command's exit code.
        --title T     what the run is doing (shown in the viewer and pushes)
        --harness H   opencode | freehand | ... (used to read token totals)
        --cwd DIR     working directory (default: current)
        --tail N      lines of output to print at the end (default 40)
        --echo        also stream output to stdout

  claude-delegate serve [--addr 127.0.0.1:7788]
      Serve the runs read-only (page, JSON, live log stream). No auth: keep it
      on loopback and front it with e.g. 'tailscale serve'.

  claude-delegate list [--n 20]          Recent runs on this machine
  claude-delegate show <id> [--lines 40] One run's record and its last lines
  claude-delegate version

Files: ~/.claude-delegate (or $CLAUDE_DELEGATE_HOME): config.json, runs/<id>/.`)
}

func open() (delegate.Store, delegate.Config, error) {
	root, err := delegate.DefaultRoot()
	if err != nil {
		return delegate.Store{}, delegate.Config{}, err
	}
	cfg, err := delegate.LoadConfig(root)
	if err != nil {
		return delegate.Store{}, cfg, fmt.Errorf("config: %w", err)
	}
	return delegate.Store{Root: root}, cfg, nil
}

func runRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	title := fs.String("title", "", "what the run is doing")
	harness := fs.String("harness", "", "opencode, freehand, ...")
	cwd := fs.String("cwd", "", "working directory")
	tail := fs.Int("tail", 40, "lines of output to print at the end")
	echo := fs.Bool("echo", false, "also stream output to stdout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	command := fs.Args()
	if len(command) == 0 {
		fmt.Fprintln(os.Stderr, "claude-delegate run: give the command after --")
		return 2
	}
	store, cfg, err := open()
	if err != nil {
		fmt.Fprintln(os.Stderr, "claude-delegate:", err)
		return 1
	}
	if *harness == "" {
		*harness = guessHarness(command)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	opts := delegate.Options{
		Title:    *title,
		Harness:  *harness,
		Cwd:      *cwd,
		Command:  command,
		Store:    store,
		Config:   cfg,
		Notifier: delegate.NewNotifier(cfg.Ntfy),
		Logf: func(f string, a ...any) {
			fmt.Fprintf(os.Stderr, "claude-delegate: "+f+"\n", a...)
		},
		Started: func(r *delegate.Run) {
			line := fmt.Sprintf("claude-delegate: run %s started\nclaude-delegate: log %s", r.ID, store.LogPath(r.ID))
			if u := cfg.RunURL(r.ID); u != "" {
				line += "\nclaude-delegate: watch at " + u
			}
			fmt.Println(line)
		},
	}
	if *echo {
		opts.Echo = os.Stdout
	}
	r, err := delegate.Supervise(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "claude-delegate:", err)
		if r == nil {
			return 1
		}
	}
	if !*echo {
		if out, err := delegate.TailLines(store.LogPath(r.ID), *tail, 256<<10); err == nil && out != "" {
			fmt.Printf("----- last %d lines -----\n%s\n-------------------------\n", *tail, out)
		}
	}
	fmt.Println(summaryLine(r))
	if r.ExitCode != nil && *r.ExitCode > 0 {
		return *r.ExitCode
	}
	if r.Status != delegate.StatusSucceeded {
		return 1
	}
	return 0
}

func summaryLine(r *delegate.Run) string {
	s := fmt.Sprintf("claude-delegate: run %s %s", r.ID, r.Status)
	if r.ExitCode != nil {
		s += fmt.Sprintf(" (exit %d)", *r.ExitCode)
	}
	if r.Ended != nil {
		s += " after " + delegate.Duration(r.Ended.Sub(r.Started))
	}
	if r.Tokens != "" {
		s += ", tokens " + r.Tokens
	}
	if r.Error != "" {
		s += ": " + r.Error
	}
	return s
}

// guessHarness names the agent from the command line, looking through a
// wrapper such as wsl.exe or bash -c.
func guessHarness(command []string) string {
	joined := strings.ToLower(strings.Join(command, " "))
	switch {
	case strings.Contains(joined, "freehand"):
		return "freehand"
	case strings.Contains(joined, "opencode"):
		return "opencode"
	}
	return ""
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:7788", "listen address")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	store, cfg, err := open()
	if err != nil {
		fmt.Fprintln(os.Stderr, "claude-delegate:", err)
		return 1
	}
	if host, _, err := net.SplitHostPort(*addr); err == nil {
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			fmt.Fprintf(os.Stderr, "claude-delegate: warning: %s is not loopback; the viewer has no authentication\n", *addr)
		}
	}
	srv := &http.Server{
		Addr:              *addr,
		Handler:           (&delegate.Server{Store: store, Config: cfg}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	fmt.Printf("claude-delegate: serving %s runs from %s at http://%s/\n", cfg.Machine, store.Root, *addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, "claude-delegate:", err)
		return 1
	}
	return 0
}

func runList(args []string) int {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	n := fs.Int("n", 20, "how many runs")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	store, _, err := open()
	if err != nil {
		fmt.Fprintln(os.Stderr, "claude-delegate:", err)
		return 1
	}
	runs, err := store.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, "claude-delegate:", err)
		return 1
	}
	if len(runs) > *n {
		runs = runs[:*n]
	}
	now := time.Now()
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tHARNESS\tSTARTED\tTIME\tTITLE")
	for _, r := range runs {
		end := now
		if r.Ended != nil {
			end = *r.Ended
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Effective(now), r.Harness,
			r.Started.Local().Format("01-02 15:04"), delegate.Duration(end.Sub(r.Started)), r.Title)
	}
	tw.Flush()
	return 0
}

func runShow(args []string) int {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	lines := fs.Int("lines", 40, "lines of output to print")
	// Accept the id before or after the flags.
	var key string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		key, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if key == "" && fs.NArg() > 0 {
		key = fs.Arg(0)
	}
	if key == "" {
		fmt.Fprintln(os.Stderr, "claude-delegate show: give a run id (or a unique part of one)")
		return 2
	}
	store, _, err := open()
	if err != nil {
		fmt.Fprintln(os.Stderr, "claude-delegate:", err)
		return 1
	}
	r, err := store.Resolve(key)
	if err != nil {
		fmt.Fprintln(os.Stderr, "claude-delegate:", err)
		return 1
	}
	now := time.Now()
	end := now
	if r.Ended != nil {
		end = *r.Ended
	}
	fmt.Printf("run      %s\ntitle    %s\nstatus   %s\nharness  %s\nmachine  %s\ncwd      %s\ncommand  %s\nstarted  %s (%s)\n",
		r.ID, r.Title, r.Effective(now), r.Harness, r.Machine, r.Cwd, strings.Join(r.Command, " "),
		r.Started.Local().Format(time.DateTime), delegate.Duration(end.Sub(r.Started)))
	if r.Effective(now) == delegate.StatusRunning {
		fmt.Printf("output   %d bytes, last %s ago\n", r.Bytes, delegate.Duration(now.Sub(r.LastOutput)))
	}
	if r.ExitCode != nil {
		fmt.Printf("exit     %d\n", *r.ExitCode)
	}
	if r.Tokens != "" {
		fmt.Printf("tokens   %s\n", r.Tokens)
	}
	if r.Error != "" {
		fmt.Printf("error    %s\n", r.Error)
	}
	fmt.Printf("log      %s\n", store.LogPath(r.ID))
	if out, err := delegate.TailLines(store.LogPath(r.ID), *lines, 256<<10); err == nil && out != "" {
		fmt.Printf("----- last %d lines -----\n%s\n", *lines, out)
	}
	return 0
}
