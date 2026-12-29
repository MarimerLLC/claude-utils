package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/MarimerLLC/claude-utils/internal/config"
	"github.com/MarimerLLC/claude-utils/internal/gitwt"
	"github.com/MarimerLLC/claude-utils/internal/project"
	syncpkg "github.com/MarimerLLC/claude-utils/internal/sync"
)

const (
	defaultBranch    = "main"
	mergeDriverName  = "claude-memory-index"
	gitattributesRel = ".gitattributes"
)

// runInit handles `claude-memsync init [flags]`.
func runInit(args []string) int {
	flags := flag.NewFlagSet("init", flag.ContinueOnError)
	remote := flags.String("remote", "", "git remote URL to sync against (e.g. git@github.com:user/claude-memories.git)")
	syncDir := flags.String("sync-dir", "", "override sync work-tree (default: ~/.claudesync)")
	claudeDir := flags.String("claude-dir", "", "override Claude projects directory (default: ~/.claude/projects)")
	force := flags.Bool("force", false, "re-init even if sync-dir already exists")

	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *remote == "" {
		fmt.Fprintln(os.Stderr, "init: --remote is required")
		flags.Usage()
		return 2
	}

	cfg := config.Defaults()
	if *syncDir != "" {
		cfg.SyncDir = *syncDir
	}
	if *claudeDir != "" {
		cfg.ClaudeProjectsDir = *claudeDir
	}
	cfg.RemoteURL = *remote

	driver, err := config.DiscoverMergeDriver()
	if err != nil {
		fmt.Fprintln(os.Stderr, "init: cannot locate claude-memmerge:", err)
		return 1
	}
	cfg.MergeDriverPath = driver
	// Re-init (--force) rewrites config.json. Keep its aliases, or an aliased
	// project would be published again under its own path.
	switch prev, err := config.Load(cfg.Path()); {
	case err == nil:
		cfg.ProjectAliases = prev.ProjectAliases
	case !errors.Is(err, fs.ErrNotExist):
		fmt.Fprintln(os.Stderr, "init: can't read the existing config, and re-initializing would drop its projectAliases:", err)
		fmt.Fprintln(os.Stderr, "init: fix or delete it, then run init again")
		return 1
	}

	if err := bootstrap(cfg, *force); err != nil {
		fmt.Fprintln(os.Stderr, "init failed:", err)
		return 1
	}
	return 0
}

func bootstrap(cfg config.Config, force bool) error {
	// Step 1: ensure SyncDir exists / is empty.
	info, err := os.Stat(cfg.SyncDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// fine, will be created by clone
	case err != nil:
		return fmt.Errorf("stat %s: %w", cfg.SyncDir, err)
	default:
		if !info.IsDir() {
			return fmt.Errorf("%s exists and is not a directory", cfg.SyncDir)
		}
		if !force {
			entries, _ := os.ReadDir(cfg.SyncDir)
			if len(entries) > 0 {
				return fmt.Errorf("%s already exists and is non-empty (pass --force to re-use)", cfg.SyncDir)
			}
		}
	}

	repo := gitwt.New(cfg.SyncDir)

	// Step 2: clone, falling back to init+remote-add for empty repos.
	if err := os.MkdirAll(filepath.Dir(cfg.SyncDir), 0700); err != nil {
		return err
	}
	cloned, cloneErr := tryClone(repo, cfg.RemoteURL)
	if !cloned {
		// Clone failed (likely empty repo) — init local and add remote.
		fmt.Fprintln(os.Stderr, "clone returned empty/failed, initializing locally:", cloneErr)
		if err := repo.Init(defaultBranch); err != nil {
			return fmt.Errorf("init local repo: %w", err)
		}
		if err := repo.SetRemote(cfg.RemoteURL); err != nil {
			return fmt.Errorf("add remote: %w", err)
		}
	}

	// Step 3: configure merge driver and gitattributes.
	if err := repo.ConfigSet(fmt.Sprintf("merge.%s.name", mergeDriverName), "claude memory index merge"); err != nil {
		return err
	}
	// Use forward slashes in the driver path: git invokes the driver command
	// through its bundled sh, which treats backslashes as escapes — a Windows
	// path like S:\src\...\claude-memmerge.exe would be mangled to
	// S:srcclaude-memmerge.exe ("command not found"), silently disabling the
	// MEMORY.md union merge. Forward slashes work for Windows exe invocation and
	// survive sh unquoted or quoted.
	driverCmd := fmt.Sprintf("%s %%O %%A %%B %%L %%P", quoteIfSpaces(filepath.ToSlash(cfg.MergeDriverPath)))
	if err := repo.ConfigSet(fmt.Sprintf("merge.%s.driver", mergeDriverName), driverCmd); err != nil {
		return err
	}
	if err := writeGitattributes(cfg.SyncDir); err != nil {
		return fmt.Errorf("write .gitattributes: %w", err)
	}
	if err := writeGitignore(cfg.SyncDir); err != nil {
		return fmt.Errorf("write .gitignore: %w", err)
	}

	// Step 4: write config.json.
	if err := config.Save(cfg); err != nil {
		return fmt.Errorf("save config: %w", err)
	}

	// Step 5: bidirectional reconcile of Claude tree ↔ mirror.
	mirrorProjects := filepath.Join(cfg.SyncDir, "projects")
	if err := os.MkdirAll(mirrorProjects, 0700); err != nil {
		return err
	}
	roots := syncpkg.Roots{Claude: cfg.ClaudeProjectsDir, Mirror: mirrorProjects}

	// Build the fingerprint index and import any legacy path-keyed dirs the
	// remote already carries (from a pre-fingerprint version or another machine)
	// into their fingerprint keys before reconciling local memories in. Legacy
	// dirs are kept (see MigrateLayout) unless pruneLegacyDirs is set.
	prevIdx, err := project.Load(cfg.SyncDir)
	if err != nil {
		prevIdx = nil // unreadable saved index: rebuild from scratch
	}
	idx, err := project.Build(cfg.ClaudeProjectsDir, prevIdx)
	if err != nil {
		return fmt.Errorf("build project index: %w", err)
	}
	for _, w := range syncpkg.ApplyAliases(roots, idx, cfg.ProjectAliases) {
		fmt.Fprintln(os.Stderr, w)
	}
	if moved := syncpkg.FollowRedirects(roots, idx); len(moved) > 0 {
		fmt.Printf("following moved-to redirects for %d project(s)\n", len(moved))
	}
	if prevIdx != nil {
		adopted, rep := syncpkg.AdoptRekeyed(roots, prevIdx.All(), idx, syncpkg.MigrateOptions{
			Prior:       syncpkg.PriorVersionIn(repo),
			Base:        syncpkg.SharedVersionIn(repo),
			LegacyLater: syncpkg.ChangedLaterIn(repo),
		})
		for _, e := range rep.Errors {
			fmt.Fprintln(os.Stderr, e)
		}
		if len(adopted) > 0 {
			fmt.Printf("re-keyed %d project(s)\n", len(adopted))
		}
	}
	migState, err := syncpkg.LoadMigrationState(cfg.SyncDir)
	if err != nil {
		migState = syncpkg.NewMigrationState()
	}
	migRep, err := syncpkg.MigrateLayout(roots, idx, syncpkg.MigrateOptions{
		State:       migState,
		Prior:       syncpkg.PriorVersionIn(repo),
		Base:        syncpkg.SharedVersionIn(repo),
		LegacyLater: syncpkg.ChangedLaterIn(repo),
		Prune:       cfg.PruneLegacyDirs,
		HadLegacy:   syncpkg.HadLegacyIn(repo),
	})
	if err != nil {
		return fmt.Errorf("migrate layout: %w", err)
	}
	printReport(migRep)
	if err := migState.Save(cfg.SyncDir); err != nil {
		fmt.Fprintln(os.Stderr, "save migration state:", err)
	}

	// First-time init: no manifest yet. Pass nil so Reconcile doesn't try
	// to propagate deletes (with no prior state, "missing in Claude" can't
	// be distinguished from "this PC never had it").
	report, err := syncpkg.Reconcile(roots, idx, nil)
	if err != nil {
		return fmt.Errorf("reconcile: %w", err)
	}
	printReport(report)
	if err := idx.Save(cfg.SyncDir); err != nil {
		fmt.Fprintln(os.Stderr, "save project index:", err)
	}

	// Step 6: stage + commit + push.
	if err := repo.AddAll(); err != nil {
		return fmt.Errorf("git add: %w", err)
	}
	committed, err := repo.Commit("init: bootstrap from " + hostname())
	if err != nil {
		return fmt.Errorf("git commit: %w", err)
	}
	if committed {
		fmt.Fprintln(os.Stderr, "committed bootstrap snapshot")
	} else {
		fmt.Fprintln(os.Stderr, "no local changes to commit")
	}
	if cloned || committed {
		if err := repo.Push(defaultBranch); err != nil {
			return fmt.Errorf("git push: %w", err)
		}
		fmt.Fprintln(os.Stderr, "pushed to", cfg.RemoteURL)
	}

	// Capture the post-init Claude state so the first Reconcile after the
	// daemon starts can correctly detect deletions.
	if m, err := syncpkg.BuildFromClaudeTree(cfg.ClaudeProjectsDir); err == nil {
		if err := m.Save(cfg.SyncDir); err != nil {
			fmt.Fprintln(os.Stderr, "save manifest:", err)
		}
	}

	fmt.Fprintln(os.Stderr, "init OK")
	fmt.Fprintln(os.Stderr, "  sync dir:        ", cfg.SyncDir)
	fmt.Fprintln(os.Stderr, "  claude projects: ", cfg.ClaudeProjectsDir)
	fmt.Fprintln(os.Stderr, "  distilled:       ", cfg.DistilledPath())
	fmt.Fprintln(os.Stderr, "  remote:          ", cfg.RemoteURL)
	fmt.Fprintln(os.Stderr, "  merge driver:    ", cfg.MergeDriverPath)
	printDistillPermissionHint(cfg)
	return nil
}

// printDistillPermissionHint suggests the one-time Claude Code permission rule
// that lets the /distill and /distill-apply skills read and write the shared
// catalog without prompting under default (non-bypass) permissions. The write
// side must be spelled Edit(path), not Write(path): Claude Code matches file
// permission checks against Edit rules only (they cover every file-editing
// tool), and warns at startup about any Write(path) allow rule. We only
// advise — editing the user's global settings.json is left to them (or the
// update-config skill), since it is theirs to own.
func printDistillPermissionHint(cfg config.Config) {
	dir := filepath.ToSlash(cfg.DistilledPath())
	fmt.Fprintln(os.Stderr)
	fmt.Fprintln(os.Stderr, "To let the /distill skills use the catalog without permission prompts,")
	fmt.Fprintln(os.Stderr, "add this to ~/.claude/settings.json (permissions.allow):")
	fmt.Fprintf(os.Stderr, "  \"Read(%s/**)\",\n", dir)
	fmt.Fprintf(os.Stderr, "  \"Edit(%s/**)\"\n", dir)
}

// tryClone attempts `git clone <url> <dir>`. Returns (true, nil) on success,
// (false, err) on failure. An empty-repo error is one common failure.
func tryClone(repo *gitwt.Repo, url string) (bool, error) {
	if err := repo.Clone(url); err != nil {
		return false, err
	}
	return true, nil
}

func writeGitattributes(syncDir string) error {
	path := filepath.Join(syncDir, gitattributesRel)
	content := fmt.Sprintf("# Managed by claude-memsync — semantic merge for memory index files.\nMEMORY.md merge=%s\n", mergeDriverName)
	return os.WriteFile(path, []byte(content), 0600)
}

// writeGitignore excludes per-PC daemon state from the sync repo. config.json
// embeds machine-specific paths (e.g. MergeDriverPath), so it must NOT be
// shared across workstations; each PC writes its own at init time. Likewise,
// daemon.pid is runtime state and *.from-remote-* are local conflict backups
// surfaced for the user — none of these should propagate.
func writeGitignore(syncDir string) error {
	path := filepath.Join(syncDir, ".gitignore")
	content := `# Managed by claude-memsync — local-only daemon state, must not sync.
config.json
daemon.pid
.state/
*.tmp
*.tmp.*
*.from-remote-*
# Distilled catalog index is a derived artifact; each PC regenerates it locally
# from the synced entry files (avoids merge conflicts on the generated table).
distilled/DISTILLED.md
`
	return os.WriteFile(path, []byte(content), 0600)
}

func quoteIfSpaces(p string) string {
	if strings.ContainsAny(p, " \t") {
		return `"` + p + `"`
	}
	return p
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return h
}

func printReport(r syncpkg.SyncReport) {
	if len(r.CopiedToMirror) > 0 {
		fmt.Fprintf(os.Stderr, "copied %d files Claude → mirror\n", len(r.CopiedToMirror))
	}
	if len(r.CopiedToClaude) > 0 {
		fmt.Fprintf(os.Stderr, "copied %d files mirror → Claude\n", len(r.CopiedToClaude))
	}
	if len(r.Merged) > 0 {
		fmt.Fprintf(os.Stderr, "semantically merged %d MEMORY.md files\n", len(r.Merged))
	}
	if len(r.BackedUp) > 0 {
		fmt.Fprintf(os.Stderr, "%d collisions saved as .from-remote-* in the mirror\n", len(r.BackedUp))
	}
	if len(r.RemovedFromMirror) > 0 {
		fmt.Fprintf(os.Stderr, "removed %d deleted files from the mirror\n", len(r.RemovedFromMirror))
	}
	if len(r.RemovedFromClaude) > 0 {
		fmt.Fprintf(os.Stderr, "removed %d deleted files from other local checkouts\n", len(r.RemovedFromClaude))
	}
	if len(r.PrunedLegacy) > 0 {
		fmt.Fprintf(os.Stderr, "pruned %d legacy path-keyed mirror files\n", len(r.PrunedLegacy))
	}
}
