package sync

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	tick := func() {
		t.Helper()
		m, err := LoadManifest(b.Dir)
		if err != nil {
			t.Fatal(err)
		}
		l.rebuildIndex(b, roots)
		l.migrate(b, roots)
		if _, err := Reconcile(roots, l.idx, m); err != nil {
			t.Fatal(err)
		}
		if err := l.syncOnce(b, roots, true); err != nil {
			t.Fatal(err)
		}
		l.refreshManifest(roots)
	}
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
