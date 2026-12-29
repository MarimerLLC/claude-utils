package sync

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MarimerLLC/claude-utils/internal/gitwt"
	"github.com/MarimerLLC/claude-utils/internal/project"
)

func pathIndex(locals ...string) *project.Index {
	idx := project.NewIndex()
	for _, lh := range locals {
		idx.Set(lh, project.Entry{Key: lh, Method: project.MethodPath})
	}
	return idx
}

func keyOf(idx *project.Index, lh string) string {
	e, _ := idx.Get(lh)
	return e.Key
}

func TestApplyAliases_Spellings(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	homeSrc := project.EncodePath(filepath.Join(home, "src"))
	for _, tc := range []struct{ from, to, local, want string }{
		{"/home/me/src", `S:\src`, "-home-me-src", "S--src"},
		{"/home/me/src/", `S:\src\`, "-home-me-src", "S--src"},
		{"-home-me-src", "S--src", "-home-me-src", "S--src"},
		{"~/src", `S:\src`, homeSrc, "S--src"},
		{`S:\src`, "/home/me/src", "S--src", "-home-me-src"},
		{"/home/me/src", `S:\`, "-home-me-src", "S--"},
		{"/home/me/src", testKey, "-home-me-src", testKey},
	} {
		idx := pathIndex(tc.local)
		if w := ApplyAliases(Roots{Mirror: t.TempDir()}, idx, map[string]string{tc.from: tc.to}); len(w) != 0 {
			t.Errorf("%q -> %q: warnings %v", tc.from, tc.to, w)
		}
		if e, _ := idx.Get(tc.local); e.Key != tc.want || e.Method != project.MethodAlias {
			t.Errorf("%q -> %q: entry %+v, want key %s", tc.from, tc.to, e, tc.want)
		}
	}
}

func TestApplyAliases_IgnoresUnusable(t *testing.T) {
	for name, aliases := range map[string]map[string]string{
		"empty target": {"/a": ""},
		"empty source": {"": "/b"},
		"tilde target": {"/a": "~/b"},
		"chained":      {"/a": "/c", "/c": "/d"},
		"same twice":   {"/a": "/b", "/a/": "/b"},
		"cycle":        {"/a": "/c", "/c": "/a"},
	} {
		idx := pathIndex("-a", "-b")
		if w := ApplyAliases(Roots{Mirror: t.TempDir()}, idx, aliases); len(w) == 0 {
			t.Errorf("%s: no warning", name)
		}
		if name != "same twice" && keyOf(idx, "-a") != "-a" {
			t.Errorf("%s: -a re-keyed to %s", name, keyOf(idx, "-a"))
		}
	}
	// A project never opened here isn't invented.
	idx := pathIndex()
	ApplyAliases(Roots{Mirror: t.TempDir()}, idx, map[string]string{"/a": "/b"})
	if len(idx.All()) != 0 {
		t.Errorf("index = %v, want empty", idx.All())
	}
}

// The target may have moved on to a fingerprint key, as a redirect left by a
// pruning PC or as a git project on this one.
func TestApplyAliases_FollowsTargetsKey(t *testing.T) {
	r, _ := reconcileFixture(t)
	if err := writeRedirect(filepath.Join(r.Mirror, "S--src"), testKey); err != nil {
		t.Fatal(err)
	}
	idx := pathIndex("-a", "-b")
	idx.Set("-git", project.Entry{Key: "g-bbbbbbbbbbbb", Method: project.MethodRemote})
	ApplyAliases(r, idx, map[string]string{"/a": `S:\src`, "/b": "/git"})
	if keyOf(idx, "-a") != testKey || keyOf(idx, "-b") != "g-bbbbbbbbbbbb" {
		t.Errorf("keys = %s, %s", keyOf(idx, "-a"), keyOf(idx, "-b"))
	}
}

// End to end over a real remote. PC A keeps S:\src; PC B has already synced it
// (so it holds a materialized S--src folder) and has a memory of its own in
// ~/src. Adding the alias merges the two, edits and deletes then flow both ways,
// and nothing touches the mirror dir named after B's own path. Removing the
// alias separates them again without losing anything.
func TestAlias_SharesPlainFolderAcrossPCs(t *testing.T) {
	_, a, b := conflictFixture(t)
	const lh = "-home-me-src"
	smem := "projects/S--src/memory/"
	own := "projects/" + lh + "/memory/"

	writeAt(t, a, smem+"MEMORY.md", "# Src\n\n## Win\n- [one](one.md)\n")
	writeAt(t, a, smem+"one.md", "one v1\n")
	writeAt(t, a, own+"other-pc.md", "a third PC with B's path but no alias\n")
	commitAll(t, a, "seed")
	mustGit(t, a, "push", "-q", "origin", "main")
	mustPull(t, b)

	claude := t.TempDir()
	roots := Roots{Claude: claude, Mirror: filepath.Join(b.Dir, "projects")}
	writeMem(t, claude, "S--src", "MEMORY.md", "# Src\n\n## Win\n- [one](one.md)\n")
	writeMem(t, claude, "S--src", "one.md", "one v1\n")
	writeMem(t, claude, lh, "MEMORY.md", "# Src\n\n## Linux\n- [two](two.md)\n")
	writeMem(t, claude, lh, "two.md", "two\n")

	l := testLoop(b)
	l.migState = NewMigrationState()
	l.Cfg.PruneLegacyDirs = true // must not prune B's own path dir
	l.idx = pathIndex(lh, "S--src")
	l.Cfg.ProjectAliases = map[string]string{"/home/me/src": `S:\src`}
	tick := func() { t.Helper(); aliasTick(t, l, b, roots) }
	tick()
	tick() // stable across rebuilds

	if keyOf(l.idx, lh) != "S--src" {
		t.Fatalf("key = %s", keyOf(l.idx, lh))
	}
	mustPull(t, a)
	if readAt(t, a, smem+"two.md") != "two\n" || readMem(t, claude, lh, "one.md") != "one v1\n" {
		t.Fatal("memories not shared both ways")
	}
	want := readAt(t, a, smem+"MEMORY.md")
	for _, part := range []string{"## Win", "## Linux", "one.md", "two.md"} {
		if !strings.Contains(want, part) {
			t.Errorf("shared MEMORY.md lacks %q:\n%s", part, want)
		}
	}
	if readMem(t, claude, lh, "MEMORY.md") != want {
		t.Error("B's MEMORY.md differs from the shared one")
	}

	// A edits; B deletes, through the watcher path.
	commitAt(t, a, smem+"one.md", "one v2\n", true)
	tick()
	if readMem(t, claude, lh, "one.md") != "one v2\n" {
		t.Error("A's edit didn't reach the aliased folder")
	}
	if err := os.Remove(filepath.Join(claude, lh, "memory", "two.md")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveFromMirror(roots, l.idx, lh, "two.md"); err != nil {
		t.Fatal(err)
	}
	tick()
	mustPull(t, a)
	if _, err := os.Stat(filepath.Join(a.Dir, smem, "two.md")); !os.IsNotExist(err) {
		t.Error("B's delete didn't reach A")
	}

	// The unaliased PC's dir is neither imported, pruned nor redirected.
	if memExists(t, claude, lh, "other-pc.md") || redirectOf(t, roots.Mirror, lh) != "" ||
		readAt(t, a, own+"other-pc.md") == "" {
		t.Error("the mirror dir named after B's own path was touched")
	}

	// Remove the alias: separate again, shared set intact, B keeps its copy.
	l.Cfg.ProjectAliases = nil
	tick()
	if keyOf(l.idx, lh) != lh {
		t.Fatalf("after removal key = %s, want %s", keyOf(l.idx, lh), lh)
	}
	mustPull(t, a)
	if readAt(t, a, smem+"one.md") != "one v2\n" || readMem(t, claude, lh, "one.md") != "one v2\n" ||
		readAt(t, a, own+"one.md") != "one v2\n" {
		t.Error("removing the alias lost memories")
	}
}

// aliasFixture is PC B with ~/src (-home-me-src) about to be aliased to S:\src,
// whose shared notes.md is already synced to B's materialized S--src folder.
func aliasFixture(t *testing.T) (l *Loop, repo *gitwt.Repo, roots Roots) {
	t.Helper()
	_, _, b := conflictFixture(t)
	commitAt(t, b, "projects/S--src/memory/notes.md", "shared v1\n", true)
	roots = Roots{Claude: t.TempDir(), Mirror: filepath.Join(b.Dir, "projects")}
	writeMem(t, roots.Claude, "S--src", "notes.md", "shared v1\n")
	l = testLoop(b)
	l.migState = NewMigrationState()
	l.idx = pathIndex("S--src")
	l.Cfg.ProjectAliases = map[string]string{"/home/me/src": `S:\src`}
	return l, b, roots
}

func aliasTick(t *testing.T, l *Loop, repo *gitwt.Repo, roots Roots) {
	t.Helper()
	l.rebuildIndex(repo, roots)
	m, err := LoadManifest(repo.Dir)
	if err != nil {
		t.Fatal(err)
	}
	l.migrate(repo, roots)
	if _, err := Reconcile(roots, l.idx, m); err != nil {
		t.Fatal(err)
	}
	if err := l.syncOnce(repo, roots, true); err != nil {
		t.Fatal(err)
	}
	l.refreshManifest(roots)
}

// A file cleared from the folder before aliasing was deleted from its old set,
// not from the shared one.
func TestAlias_EarlierLocalDeleteDoesNotReachSharedSet(t *testing.T) {
	l, b, roots := aliasFixture(t)
	writeMem(t, roots.Claude, "-home-me-src", "notes.md", "mine\n")
	l.idx = pathIndex("S--src", "-home-me-src")
	l.refreshManifest(roots)
	if err := os.Remove(filepath.Join(roots.Claude, "-home-me-src", "memory", "notes.md")); err != nil {
		t.Fatal(err)
	}
	aliasTick(t, l, b, roots)
	if !memExists(t, roots.Mirror, "S--src", "notes.md") {
		t.Fatal("aliasing deleted the shared memory")
	}
	if got := readMem(t, roots.Claude, "-home-me-src", "notes.md"); got != "shared v1\n" {
		t.Errorf("aliased copy = %q", got)
	}
}

// The materialized S--src copy is stale once the alias merges a newer version
// into the key; it must not win the reconcile that follows.
func TestAlias_NewerLocalVersionSurvivesStaleSibling(t *testing.T) {
	l, b, roots := aliasFixture(t)
	old := note("2026-01-01T00:00:00Z", "shared v1\n")
	newer := note("2026-02-02T00:00:00Z", "mine, newer\n")
	commitAt(t, b, "projects/S--src/memory/notes.md", old, true)
	writeMem(t, roots.Claude, "S--src", "notes.md", old)
	writeMem(t, roots.Claude, "-home-me-src", "notes.md", newer)
	l.idx = pathIndex("S--src", "-home-me-src")
	aliasTick(t, l, b, roots)
	for _, p := range []string{
		readMem(t, roots.Mirror, "S--src", "notes.md"),
		readMem(t, roots.Claude, "S--src", "notes.md"),
		readMem(t, roots.Claude, "-home-me-src", "notes.md"),
	} {
		if !strings.Contains(p, "mine, newer") {
			t.Errorf("a copy lost the newer version:\n%s", p)
		}
	}
}

// Before B ever opens ~/src, a third PC's own set for that path must not be
// brought down and then merged into the shared set.
func TestAlias_UnopenedSourceDoesNotImportAnotherPCsSet(t *testing.T) {
	l, b, roots := aliasFixture(t)
	commitAt(t, b, "projects/-home-me-src/memory/private.md", "PC C's\n", true)
	aliasTick(t, l, b, roots)
	aliasTick(t, l, b, roots)
	if memExists(t, roots.Mirror, "S--src", "private.md") {
		t.Error("another PC's memory reached the shared set")
	}
	if memExists(t, roots.Claude, "-home-me-src", "private.md") {
		t.Error("another PC's memory was materialized for the alias source")
	}
}

func TestApplyAliases_WarnsWhenNotInEffect(t *testing.T) {
	r := Roots{Mirror: t.TempDir()}
	if w := ApplyAliases(r, pathIndex("S--src"), map[string]string{`s:\src`: "/home/me/src"}); len(w) != 1 {
		t.Errorf("unknown source: warnings = %v", w)
	}
	idx := project.NewIndex()
	idx.Set("-a", project.Entry{Key: testKey, Method: project.MethodRemote})
	if w := ApplyAliases(r, idx, map[string]string{"/a": "/b"}); len(w) != 1 || keyOf(idx, "-a") != "-b" {
		t.Errorf("git source: warnings = %v, key = %s", w, keyOf(idx, "-a"))
	}
}

// A daemon that starts before the network is up syncs soon after it comes back,
// not at the next pull tick.
func TestRun_RetriesFailedInitialSync(t *testing.T) {
	origin, _, b := conflictFixture(t)
	away := origin + ".away"
	if err := os.Rename(origin, away); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 100)
	l := testLoop(b)
	l.Cfg.ClaudeProjectsDir = t.TempDir()
	l.Cfg.DebounceMs, l.Cfg.PullIntervalSec = 10, 3600
	l.startupRetry = 20 * time.Millisecond
	l.OnFlush = func(_ bool, err error) { results <- err }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	defer func() { cancel(); <-done }()

	if err := <-results; err == nil {
		t.Fatal("setup: initial sync succeeded without origin")
	}
	if err := os.Rename(away, origin); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(20 * time.Second)
	for {
		select {
		case err := <-results:
			if err == nil {
				return
			}
		case <-deadline:
			t.Fatal("never retried successfully")
		}
	}
}
