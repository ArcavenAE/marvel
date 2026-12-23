package session

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/arcavenae/marvel/internal/api"
)

// writeRule is everything the write block of one launch names
// (docs/design/seat-write-scope.md sections 4 and 5). Every path is a real
// path.
type writeRule struct {
	HarnessHome string
	HandoffDir  string // empty: the role declares no per-seat handoff folder
	LoginFile   string // empty: the home links to no login file
	Scope       api.WriteScope
}

// The names a listed git folder opens (section 4).
var (
	gitFolders = []string{"objects", "refs", "logs"}
	gitFiles   = []string{"index", "HEAD", "ORIG_HEAD", "COMMIT_EDITMSG", "FETCH_HEAD", "AUTO_MERGE", "packed-refs"}
)

// extraDenies holds further deny rules of the block. It is empty.
var extraDenies []string

const writeBlockHeader = "; marvel: the role's write scope (docs/design/seat-write-scope.md)\n"

func sbplLiteral(p string) string { return `(literal "` + p + `")` }
func sbplSubpath(p string) string { return `(subpath "` + p + `")` }
func sbplRegex(re string) string  { return `(regex #"` + re + `")` }

// anyCase spells a name as a pattern that matches every spelling the volume
// folds to it: each letter's whole fold orbit, as an alternation of strings and
// not a byte class, since the matcher may work on bytes.
func anyCase(name string) string {
	var b strings.Builder
	for _, c := range name {
		orbit := []string{regexp.QuoteMeta(string(c))}
		for f := unicode.SimpleFold(c); f != c; f = unicode.SimpleFold(f) {
			orbit = append(orbit, regexp.QuoteMeta(string(f)))
		}
		if len(orbit) == 1 {
			b.WriteString(orbit[0])
			continue
		}
		slices.Sort(orbit)
		b.WriteString("(" + strings.Join(orbit, "|") + ")")
	}
	return b.String()
}

// linkIntoScope reports why a protected path that is a link cannot be held by a
// deny rule: it does not resolve, or its target or a link on the way is where
// the seat may write. roots are the seat's writable folders. Links are resolved
// one part at a time, so a folder link is seen and ".." is taken from where the
// link before it leads.
func linkIntoScope(p string, roots []string) error {
	inScope := func(q string) bool {
		return slices.ContainsFunc(roots, func(r string) bool { return within(q, r) })
	}
	// real is the volume's own spelling of q, or q when it cannot be opened.
	real := func(q string) string {
		if r, err := api.RealPath(q); err == nil {
			return r
		}
		return q
	}
	sep := string(filepath.Separator)
	at, rest, hops := sep, strings.Split(p, sep), 0
	for len(rest) > 0 {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, part)
		fi, err := os.Lstat(next)
		if err != nil {
			if hops == 0 {
				return nil // absent: the name itself is denied
			}
			return fmt.Errorf("%q is a link that does not resolve", p)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			at = next
			continue
		}
		// p's own link is named by the deny rule; any later one is not.
		if hops > 0 && inScope(filepath.Join(real(at), part)) {
			return fmt.Errorf("%q is a link through %q, which the seat may write", p, next)
		}
		to, err := os.Readlink(next)
		if hops++; err != nil || hops > 16 {
			return fmt.Errorf("%q is a link that does not resolve", p)
		}
		if filepath.IsAbs(to) {
			at = sep
		}
		rest = append(strings.Split(to, sep), rest...)
	}
	if hops > 0 && inScope(real(at)) {
		return fmt.Errorf("%q is a link to %q, which the seat may write", p, at)
	}
	return nil
}

// granted is the filters of the names open in a listed git folder.
func granted(git string) []string {
	if git == "" {
		return nil
	}
	var out []string
	for _, d := range gitFolders {
		out = append(out, sbplSubpath(filepath.Join(git, d)))
	}
	for _, f := range gitFiles {
		p := filepath.Join(git, f)
		out = append(out, sbplLiteral(p), sbplLiteral(p+".lock"))
	}
	out = append(out, sbplLiteral(filepath.Join(git, "packed-refs.new")))
	return append(out, sbplRegex("^"+regexp.QuoteMeta(git)+`/next-index-[0-9]+\.lock$`))
}

// between returns the folders strictly between outer and inner.
func between(outer, inner string) []string {
	if inner == outer || !within(inner, outer) {
		return nil
	}
	var out []string
	for p := filepath.Dir(inner); p != outer && within(p, outer); p = filepath.Dir(p) {
		out = append(out, p)
	}
	return out
}

func unique(in []string) []string {
	var out []string
	for _, s := range in {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// writeBlock renders the sandbox-exec rules of one scoped seat. It only ever
// denies. A path that cannot sit inside a quoted literal is an error and nothing
// is rendered: unlike the privacy block, this one never drops a path.
func writeBlock(r writeRule) (string, error) {
	paths := []string{r.HarnessHome}
	for _, p := range []string{r.HandoffDir, r.LoginFile, r.Scope.GitDir} {
		if p != "" {
			paths = append(paths, p)
		}
	}
	for _, e := range r.Scope.Entries {
		paths = append(paths, e.Path)
	}
	for _, p := range paths {
		if !sbplPathSafe(p) {
			return "", fmt.Errorf("path %q cannot be named in a sandbox profile", p)
		}
	}
	git := r.Scope.GitDir
	open := granted(git)

	var scope []string
	scope = append(scope, sbplSubpath(r.HarnessHome))
	if r.HandoffDir != "" {
		scope = append(scope, sbplSubpath(r.HandoffDir))
	}
	scope = append(scope, sbplSubpath("/dev"))
	if r.LoginFile != "" {
		scope = append(scope, sbplLiteral(r.LoginFile))
	}
	for _, e := range r.Scope.Entries {
		scope = append(scope, sbplSubpath(e.Path))
	}
	scope = append(scope, open...)

	var b strings.Builder
	b.WriteString(writeBlockHeader)
	fmt.Fprintf(&b, "(deny file-write*\n  (require-not (require-any\n    %s)))\n", strings.Join(scope, "\n    "))

	var protected []string
	for _, e := range r.Scope.Entries {
		if e.Folder {
			for _, name := range api.ProtectedNames {
				protected = append(protected, filepath.Join(e.Path, name))
			}
		}
	}
	if git != "" {
		protected = append(protected, git)
	}
	protected = unique(protected)
	roots := []string{r.HarnessHome}
	if r.HandoffDir != "" {
		roots = append(roots, r.HandoffDir)
	}
	for _, e := range r.Scope.Entries {
		roots = append(roots, e.Path)
	}
	for _, p := range protected {
		if err := linkIntoScope(p, roots); err != nil {
			return "", err
		}
	}
	if len(protected) > 0 {
		var filters []string
		for _, p := range protected {
			filters = append(filters, sbplLiteral(p), sbplSubpath(p),
				sbplRegex("^"+regexp.QuoteMeta(filepath.Dir(p))+"/"+anyCase(filepath.Base(p))+"($|/)"))
			// A protected path that is a link is refused where it leads too.
			if to, err := filepath.EvalSymlinks(p); err == nil && to != p {
				if !sbplPathSafe(to) {
					return "", fmt.Errorf("path %q cannot be named in a sandbox profile", to)
				}
				filters = append(filters, sbplLiteral(to), sbplSubpath(to))
			}
		}
		fmt.Fprintf(&b, "(deny file-write* (require-all\n  (require-any\n    %s)", strings.Join(filters, "\n    "))
		if len(open) > 0 {
			fmt.Fprintf(&b, "\n  (require-not (require-any\n    %s))", strings.Join(open, "\n    "))
		}
		b.WriteString("))\n")
	}

	// What must stay in place: it cannot be removed or renamed. The granted git
	// files are left out, since git replaces them by renaming its lock file.
	stay := []string{r.HarnessHome}
	for _, e := range r.Scope.Entries {
		stay = append(stay, e.Path)
	}
	for _, p := range []string{r.HandoffDir, r.LoginFile, git} {
		if p != "" {
			stay = append(stay, p)
		}
	}
	if git != "" {
		for _, d := range gitFolders {
			stay = append(stay, filepath.Join(git, d))
		}
	}
	inner := append(slices.Clone(protected), stay...)
	for _, e := range r.Scope.Entries {
		for _, p := range inner {
			stay = append(stay, between(e.Path, p)...)
		}
	}
	if stay = unique(stay); len(stay) > 0 {
		for i := range stay {
			stay[i] = sbplLiteral(stay[i])
		}
		fmt.Fprintf(&b, "(deny file-write-unlink (require-any\n  %s))\n", strings.Join(stay, "\n  "))
	}

	if r.LoginFile != "" {
		fmt.Fprintf(&b, "(deny file-write-create file-write-unlink file-write-mode file-write-owner\n  file-write-flags file-write-times file-write-acl file-write-xattr file-write-setugid\n  %s)\n", sbplLiteral(r.LoginFile))
		// A second name for it, in a write path, would not carry that rule.
		fmt.Fprintf(&b, "(deny file-link %s)\n", sbplLiteral(r.LoginFile))
	}
	if len(open) > 0 {
		fmt.Fprintf(&b, "(deny file-write-create (require-all (vnode-type SYMLINK)\n  (require-any\n    %s)))\n", strings.Join(open, "\n    "))
	}
	b.WriteString("(deny system-fcntl (fcntl-command 80 110))\n")
	for _, rule := range extraDenies {
		b.WriteString(rule + "\n")
	}
	return b.String(), nil
}
