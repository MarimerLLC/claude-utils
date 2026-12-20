---
name: delegate
description: Hand a well-specified coding task to a local-model agent harness
  (OpenCode, Freehand, or similar) through claude-delegate, so the person can
  watch it from another device and Claude spends few tokens supervising it.
  Use when the user asks to delegate, offload or hand a task to opencode,
  freehand or a local model, or to run one "under claude-delegate".
---

# delegate — run a coding agent under claude-delegate

The point of delegating is to keep Claude's tokens for the parts that need
judgment (the spec, the review, the hard fixes) while a cheaper agent does the
typing. Supervising is where that saving leaks away: every turn Claude takes
re-reads its whole context, so polling a log every few minutes in a long
session can cost more than the delegated work saved. This workflow keeps
supervision to one launch and one read.

## 1. Prepare

- Work in a **git worktree** on its own branch, never the main checkout.
- Write the task spec to a file the agent can read (in the worktree, kept out of
  git with `.git/info/exclude`, or in the session scratchpad). Include: the
  goal, the decisions already made, files to look at, constraints (no commits,
  no pushes, stay in scope), and the checks that must pass (build, tests).
  Ask the agent to end with a short report: what changed, check results, open
  questions.
- Check `claude-delegate version` works. If it is missing, tell the user and
  stop; don't fall back to an unsupervised run without saying so.

## 2. Launch: once, in the background

Run it with the Bash/PowerShell tool's **`run_in_background`**:

```sh
claude-delegate run --title "<short task name, e.g. #968 read images>" --harness opencode -- \
  opencode run --auto --title "<same>" "Read the task spec at <path> and carry it out. Do not commit."
```

```sh
claude-delegate run --title "<task>" --harness freehand -- \
  freehand -p "Read the task spec in .freehand-task.md and carry it out. Do not commit."
```

For an agent that lives in WSL, wrap it: `-- wsl.exe -d <distro> -- bash /path/to/script.sh`
(put the `cd` and the agent command in the script).

The first lines of output give the run id, the log path and (when configured)
a `watch at <url>` link. **Tell the user that link** so they can follow along;
then continue with other work or end the turn.

## 3. Wait without polling

- Do **not** loop on `sleep` + reading the log. The harness notifies the session
  when the background task exits.
- If the user asks how it is going, or you have reason to think it is stuck,
  take one cheap look: `claude-delegate show <id> --lines 20` (any unique part of
  the id works). It shows status, how long since the last output, and the tail.
- The user may also get a "quiet" push notification if the run prints nothing
  for a while; a long silent stretch usually means a hung test or command.

## 4. Read the result

When the task completes, read its output file: the end of it is a short block
with the last lines of the agent's output and a summary line:

```text
claude-delegate: run <id> succeeded (exit 0) after 12m 7s, tokens in 17.8M (99% cached) out 100.7K
```

Then verify independently. Don't trust the agent's claims of green:

1. Build and run the tests yourself.
2. Review the diff (`git diff`) against the spec's decisions.
3. Fix small problems yourself; for larger ones, write a follow-up spec and
   delegate again (back to step 2).

Only commit, push or open a PR when the user's workflow says to.

## Gotchas

- `claude-delegate run` exits with the agent's exit code; a non-zero exit is a
  failed run even if the agent's last message sounds successful.
- Status `lost` means the supervisor stopped (killed or the machine restarted)
  while the run said it was going; check whether the agent is still running
  before starting another.
- Don't run two agents in the same worktree at once.
