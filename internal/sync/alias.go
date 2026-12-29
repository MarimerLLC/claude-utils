package sync

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/MarimerLLC/claude-utils/internal/project"
)

// ApplyAliases re-keys the local projects named in aliases (config.json's
// projectAliases) onto the key they should share, and returns a message for
// each alias that was ignored, isn't in effect yet, or looks like a mistake. It is for plain folders, which have no git identity to
// line up across PCs: with {"~/src": "S:\\src"}, this PC's ~/src syncs with the
// memories another PC keeps for S:\src.
//
// Both sides may be a path or a project folder name; both reduce to the same
// thing under EncodePath, which leaves an already encoded name (or a g-/r- key)
// unchanged. A target that is itself known under another key (it redirects
// there, or is a fingerprinted project on this PC) resolves to that key.
//
// Call it after each index build and each pull, before FollowRedirects. Follow
// it with AdoptRekeyed, which merges the project's local copies into the key.
func ApplyAliases(r Roots, idx *project.Index, aliases map[string]string) (warnings []string) {
	targets := make(map[string]string, len(aliases)) // localHash → target name
	sources := make([]string, 0, len(aliases))
	raw := make([]string, 0, len(aliases))
	for from := range aliases {
		raw = append(raw, from)
	}
	sort.Strings(raw)
	for _, from := range raw {
		to := aliases[from]
		src, dst := project.EncodePath(trimPath(expandHome(from))), project.EncodePath(trimPath(to))
		_, dup := targets[src]
		switch {
		case src == "" || dst == "":
			warnings = append(warnings, fmt.Sprintf("ignoring project alias %q -> %q: both sides are required", from, to))
		case strings.HasPrefix(strings.TrimSpace(to), "~"):
			warnings = append(warnings, fmt.Sprintf("ignoring project alias %q -> %q: write the other PC's full path, not ~", from, to))
		case dup:
			warnings = append(warnings, fmt.Sprintf("ignoring project alias %q -> %q: that project already has an alias", from, to))
		case src == dst:
			// Already its own key; nothing to do.
		default:
			targets[src] = dst
			sources = append(sources, src)
		}
	}

	for _, src := range sources {
		dst := targets[src]
		if _, chained := targets[dst]; chained {
			warnings = append(warnings, fmt.Sprintf("ignoring project alias %s -> %s: the target is itself aliased", src, dst))
			continue
		}
		e, ok := idx.Get(src)
		if !ok {
			idx.Reserve(src)
			warnings = append(warnings, fmt.Sprintf("project alias %s -> %s: no project folder %s in %s yet; it applies once that folder is opened in Claude (if it already was, check the spelling and case)", src, dst, src, r.Claude))
			continue
		}
		if e.Method == project.MethodRemote || e.Method == project.MethodRoot {
			warnings = append(warnings, fmt.Sprintf("project alias %s -> %s: this project is a git repo, which syncs with its other clones by itself; the alias overrides that", src, dst))
		}
		key := dst
		if k, ok := readRedirect(r.Mirror, dst); ok {
			key = k
		} else if t, ok := idx.Get(dst); ok {
			key = t.Key
		}
		idx.Set(src, project.Entry{Key: key, Method: project.MethodAlias, Path: e.Path, Stamp: e.Stamp})
	}
	return warnings
}

// expandHome resolves a leading ~ to this user's home directory.
func expandHome(p string) string {
	p = strings.TrimSpace(p)
	if p != "~" && !strings.HasPrefix(p, "~/") && !strings.HasPrefix(p, `~\`) {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, p[1:])
}

// trimPath drops trailing separators, which would otherwise encode to extra
// dashes, but keeps the one that makes a root ("/", "S:\").
func trimPath(p string) string {
	p = strings.TrimSpace(p)
	t := strings.TrimRight(p, `/\`)
	if t == "" || strings.HasSuffix(t, ":") {
		return p
	}
	return t
}
