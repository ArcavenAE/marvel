package session

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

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

// protectedNames are refused at the top of each write path, in any letter case.
var protectedNames = []string{".git", ".agents", ".codex", ".aws"}

// extraDenies holds further deny rules of the block. It is empty.
var extraDenies []string

const writeBlockHeader = "; marvel: the role's write scope (docs/design/seat-write-scope.md)\n"

func sbplLiteral(p string) string { return `(literal "` + p + `")` }
func sbplSubpath(p string) string { return `(subpath "` + p + `")` }
func sbplRegex(re string) string  { return `(regex #"` + re + `")` }

// anyCase spells a name as a pattern that matches it in every letter case.
func anyCase(name string) string {
	var b strings.Builder
	for _, c := range name {
		lo, up := strings.ToLower(string(c)), strings.ToUpper(string(c))
		if lo == up {
			b.WriteString(regexp.QuoteMeta(lo))
			continue
		}
		b.WriteString("[" + lo + up + "]")
	}
	return b.String()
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
			for _, name := range protectedNames {
				protected = append(protected, filepath.Join(e.Path, name))
			}
		}
	}
	if git != "" {
		protected = append(protected, git)
	}
	protected = unique(protected)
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
	var stay []string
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
