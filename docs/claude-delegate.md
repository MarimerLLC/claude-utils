# claude-delegate

Supervise the coding agents that Claude Code hands work to (OpenCode,
Freehand, or any other command), and watch them from another device.

When Claude Code delegates a task to a local-model harness, the run is
opaque: its output goes to a log file on the workstation, and the only ways to
follow it are to sit at that machine or to ask Claude to read the log. Asking
Claude is expensive. Every check re-reads Claude's whole context, so a
`sleep; tail the log` poll in a long session costs roughly that context's size
in tokens each time.

`claude-delegate` wraps the run instead:

- **`claude-delegate run -- <command>`** starts the agent, writes everything
  it prints to `~/.claude-delegate/runs/<id>/output.log`, and keeps a small
  `run.json` (title, machine, folder, command, status, exit code, token totals
  when the harness prints them). Its own stdout is tiny: one start line, then
  at the end the status and the last few lines of output. Claude can launch it
  as a background task, wait for the completion notification, and read only
  that summary.
- **`claude-delegate serve`** serves the runs read-only: a phone-friendly page
  that lists runs (this machine's and its peers') and live-tails any log over
  server-sent events.
- **Notifications** (optional, via [ntfy](https://ntfy.sh)): one when a run
  finishes or fails, and one when a run has printed nothing for a while (a
  hung test, a stuck tool call), so you hear about it without watching.

## Install

Take `claude-delegate` from a release archive (every platform is included), or build it:

```sh
go build -o bin/ ./cmd/claude-delegate
```

Put it somewhere on your `PATH` (e.g. `~/.local/bin`), so Claude Code can call
`claude-delegate` by name. Then, per machine:

1. Optionally write `~/.claude-delegate/config.json` ([Configuration](#configuration)).
2. Start the viewer and keep it running ([Watch from another device](#watch-from-another-device)).
3. Optionally publish it on your tailnet with `tailscale serve`.
4. Install the `/delegate` skill so Claude Code uses `claude-delegate` when it
   hands work to another agent: copy `skills/delegate` to `~/.claude/skills/`
   (`%USERPROFILE%\.claude\skills\` on Windows).

`claude-delegate run` works without the viewer: runs are recorded either way,
and the viewer shows them whenever it is running.

## Run something

```sh
claude-delegate run --title "#968 read images and PDFs" --harness freehand -- \
  freehand -p "Read the task spec in .freehand-task.md and carry it out."
```

```text
claude-delegate: run 20261218-182538-968-read-images-and-pdfs-3f1a started
claude-delegate: log /home/me/.claude-delegate/runs/20261218-182538-968-read-images-and-pdfs-3f1a/output.log
claude-delegate: watch at https://<host>.<tailnet>.ts.net:7788/#/run/20261218-182538-968-read-images-and-pdfs-3f1a
----- last 40 lines -----
...
-------------------------
claude-delegate: run 20261218-182538-968-read-images-and-pdfs-3f1a succeeded (exit 0) after 12m 7s, tokens in 17.8M (99% cached) out 100.7K
```

| Flag | Meaning |
|---|---|
| `--title` | What the run is doing; shown in the viewer and in notifications |
| `--harness` | `opencode`, `freehand`, … (guessed from the command when it is visible there) |
| `--cwd` | Working directory (default: current) |
| `--tail N` | Lines of output to print at the end (default 40) |
| `--echo` | Also stream the output to stdout (for a person at a terminal) |

Everything after `--` is the command, run directly (not through a shell).
Wrap it when you need a shell or another environment, for example
`-- wsl.exe -d Ubuntu -- bash /path/to/run-agent.sh` for an agent that lives in
WSL. `claude-delegate` exits with the command's exit code.

ANSI colour codes are stripped from the log. Ctrl+C (or SIGTERM) stops the
command and everything it started, and records the run as `cancelled`. On
Windows, stopping `wsl.exe` may leave the Linux side running; stop it from
inside WSL if needed.

Other commands:

```sh
claude-delegate list            # recent runs on this machine
claude-delegate show 3f1a       # one run (any unique part of its id) and its last lines
```

### From Claude Code

Start the run as a **background** task, then don't poll it: Claude Code
notifies the session when the task exits, and the summary at the end of its
output is all Claude needs to read. If something looks wrong mid-run,
`claude-delegate show <id> --lines 20` is a cheap look. `skills/delegate`
has a skill that teaches Claude this workflow.

## Watch from another device

```sh
claude-delegate serve                    # http://127.0.0.1:7788/
```

The viewer has **no authentication**. Keep it on loopback (the default) and
publish it with something that does access control. With Tailscale, only
devices on your tailnet can reach it:

```sh
tailscale serve --bg --https=7788 http://127.0.0.1:7788
```

Then open `https://<host>.<tailnet>.ts.net:7788/` on your phone. To see
several workstations from one page, list the others under `peers` in each
machine's config. The page links to the machine that holds each log.

Keep `serve` running so the page is always there:

- **Windows, whether or not anyone is logged in** (recommended for a machine you
  drive remotely, e.g. through Claude Code Remote Control): from an elevated
  PowerShell in a checkout of this repo, run

  ```powershell
  .\scripts\register-claude-delegate-viewer.ps1   # -Exe <path> if not in ~\.local\bin
  ```

  It asks for your Windows password (not a PIN) and registers the scheduled
  task "Claude Delegate Viewer": it runs as you with a stored credential, starts at
  boot, and restarts the viewer within 15 minutes if it exits. It also removes the
  Startup-folder launcher below if you had one. Re-run it after a password change.
- **Windows, only while you are logged in:** put a launcher in the Startup folder
  (`shell:startup`), for example `claude-delegate-serve.vbs`:

  ```vb
  CreateObject("WScript.Shell").Run """C:\tools\claude-delegate.exe"" serve", 0, False
  ```

- **Linux:** a systemd user unit (`~/.config/systemd/user/claude-delegate.service`)
  with `ExecStart=%h/bin/claude-delegate serve`, then
  `systemctl --user enable --now claude-delegate`
  (and `loginctl enable-linger` to keep it running without a login).

`tailscale serve --bg` is stored by the Tailscale service, so the tailnet address
keeps working after a reboot without anyone logged in.

## Configuration

`~/.claude-delegate/config.json` (or `$CLAUDE_DELEGATE_HOME/config.json`).
Every field is optional.

```json
{
  "machine": "workstation-1",
  "public_url": "https://workstation-1.<tailnet>.ts.net:7788",
  "peers": ["https://workstation-2.<tailnet>.ts.net:7788"],
  "quiet_minutes": 10,
  "notify_start": false,
  "ntfy": {
    "url": "https://ntfy.example.com",
    "topic": "agent-runs",
    "token": ""
  }
}
```

| Field | Default | Meaning |
|---|---|---|
| `machine` | hostname | Name shown for this machine's runs |
| `public_url` | — | This machine's viewer URL as other devices reach it; notifications link to the run there |
| `peers` | — | Other machines' viewer URLs, whose runs the page also lists |
| `quiet_minutes` | 10 | Notify when a run prints nothing for this long (negative: never) |
| `notify_start` | false | Also notify when a run starts |
| `ntfy.url`, `ntfy.topic` | — | Where to publish; notifications are off unless both are set |
| `ntfy.token` | — | Access token for a protected topic. `CLAUDE_DELEGATE_NTFY_TOKEN` overrides it |

A failing notification is reported on stderr and never affects the run.

## Files

```text
~/.claude-delegate/
  config.json
  runs/<id>/run.json      status, timestamps, exit code, token totals
  runs/<id>/output.log    everything the command printed (stdout + stderr)
```

While a run is going, its supervisor rewrites `run.json` every 15 seconds. A
run that still says `running` but whose heartbeat is more than two minutes old
(the supervisor was killed, or the machine rebooted) is shown as `lost`.
Runs are never deleted automatically; remove old `runs/<id>` folders when you
like.

## API

All `GET`, JSON unless noted:

| Path | Returns |
|---|---|
| `/api/runs?peers=1&limit=N` | Runs, running first, then newest; `peers=1` merges the peers' lists |
| `/api/runs/{id}` | One run |
| `/api/runs/{id}/log` | The whole log, `text/plain` |
| `/api/runs/{id}/stream?from=<offset>` | Server-sent events: `chunk` (JSON string of new text; the event id is the byte offset, so reconnects resume), `status` (the run), `skipped` (a long log starts at its last 256 KB), `end` |
