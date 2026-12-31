package session

import (
	"regexp"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

func ruleWith(entries []api.ScopeEntry, gitDir, handoff, login string) writeRule {
	return writeRule{
		HarnessHome: "/h/home",
		HandoffDir:  handoff,
		LoginFile:   login,
		Scope:       api.WriteScope{WorkDir: "/w", Entries: entries, GitDir: gitDir},
	}
}

func mustBlock(t *testing.T, r writeRule) string {
	t.Helper()
	b, err := writeBlock(r)
	if err != nil {
		t.Fatalf("writeBlock: %v", err)
	}
	if b == "" {
		t.Fatal("writeBlock rendered nothing")
	}
	return b
}

// allRules is every combination of entries, handoff, login file and git folder.
func allRules() []writeRule {
	var out []writeRule
	for _, entries := range [][]api.ScopeEntry{
		nil,
		{{Path: "/w", Folder: true}},
		{{Path: "/w/notes.md"}},
		{{Path: "/w", Folder: true}, {Path: "/w/a/b", Folder: true}},
	} {
		for _, git := range []string{"", "/w/.git"} {
			for _, handoff := range []string{"", "/s/seat"} {
				for _, login := range []string{"", "/l/auth.json"} {
					out = append(out, ruleWith(entries, git, handoff, login))
				}
			}
		}
	}
	return out
}

// forms returns every top-level rule of a block, one string each, with
// comments removed.
func forms(block string) []string {
	code := sbplCode([]byte(block))
	var out []string
	for i := 0; i < len(code); i++ {
		if code[i] != '(' {
			continue
		}
		f := sbplFormAt(code, i)
		out = append(out, strings.Join(strings.Fields(f), " "))
		i += len(f) - 1
	}
	return out
}

func rulesFor(block, head string) []string {
	var out []string
	for _, f := range forms(block) {
		if strings.HasPrefix(f, head) {
			out = append(out, f)
		}
	}
	return out
}

func TestWriteBlockOnlyDenies(t *testing.T) {
	t.Parallel()
	for _, r := range allRules() {
		b := mustBlock(t, r)
		for _, f := range forms(b) {
			if !strings.HasPrefix(f, "(deny ") {
				t.Errorf("%+v: a rule that is not a deny: %s", r, f)
			}
		}
		if strings.Contains(sbplCodeBlanked([]byte(b)), "(allow") {
			t.Errorf("%+v: the block holds an allow", r)
		}
	}
}

func TestWriteBlockNoEmptyForm(t *testing.T) {
	t.Parallel()
	empty := regexp.MustCompile(`\(\s*require-(any|all|not)\s*\)`)
	bare := regexp.MustCompile(`^\(deny [a-z* -]+\)$`)
	for _, r := range allRules() {
		b := mustBlock(t, r)
		if m := empty.FindString(sbplCode([]byte(b))); m != "" {
			t.Errorf("%+v: empty form %s", r, m)
		}
		for _, f := range forms(b) {
			if bare.MatchString(f) {
				t.Errorf("%+v: a rule with no filter: %s", r, f)
			}
		}
	}
}

// The first rule opens exactly section 4's paths.
func TestWriteBlockPaths(t *testing.T) {
	t.Parallel()
	r := ruleWith([]api.ScopeEntry{{Path: "/w/out", Folder: true}}, "/w/.git", "/s/seat", "/l/auth.json")
	first := rulesFor(mustBlock(t, r), "(deny file-write* (require-not")
	if len(first) != 1 {
		t.Fatalf("first rule: got %d", len(first))
	}
	want := []string{
		`(subpath "/h/home")`, `(subpath "/s/seat")`, `(subpath "/dev")`,
		`(literal "/l/auth.json")`, `(subpath "/w/out")`,
		`(subpath "/w/.git/objects")`, `(subpath "/w/.git/refs")`, `(subpath "/w/.git/logs")`,
		`(literal "/w/.git/packed-refs.new")`,
	}
	for _, name := range []string{"index", "HEAD", "ORIG_HEAD", "COMMIT_EDITMSG", "FETCH_HEAD", "AUTO_MERGE", "packed-refs"} {
		want = append(want, `(literal "/w/.git/`+name+`")`, `(literal "/w/.git/`+name+`.lock")`)
	}
	for _, w := range want {
		if !strings.Contains(first[0], w) {
			t.Errorf("the first rule does not open %s", w)
		}
	}
	for _, closed := range []string{`(subpath "/w/.git")`, `"/w/.git/config"`, `"/w/.git/hooks`} {
		if strings.Contains(first[0], closed) {
			t.Errorf("the first rule opens %s", closed)
		}
	}
	got := regexp.MustCompile(`\(regex #"([^"]*next-index[^"]*)"\)`).FindStringSubmatch(first[0])
	if got == nil {
		t.Fatal("no next-index pattern")
	}
	re := regexp.MustCompile(got[1])
	for _, open := range []string{"/w/.git/next-index-1.lock", "/w/.git/next-index-99999.lock"} {
		if !re.MatchString(open) {
			t.Errorf("%s is closed", open)
		}
	}
	for _, closed := range []string{
		"/w/.git/next-index-.lock", "/w/.git/next-index-1a.lock", "/w/.git/next-index-1.lock.x",
		"/w/.git/next-index-1.lock/x", "/w/.git/xnext-index-1.lock", "/w/.git/sub/next-index-1.lock",
	} {
		if re.MatchString(closed) {
			t.Errorf("%s is open", closed)
		}
	}
}

func TestWriteBlockProtectedPaths(t *testing.T) {
	t.Parallel()
	r := ruleWith([]api.ScopeEntry{{Path: "/w", Folder: true}, {Path: "/w/a/b", Folder: true}}, "", "/s/seat", "/l/auth.json")
	b := mustBlock(t, r)
	protected := rulesFor(b, "(deny file-write* (require-all")
	if len(protected) != 1 {
		t.Fatalf("protected rule: got %d", len(protected))
	}
	var res []*regexp.Regexp
	for _, m := range regexp.MustCompile(`\(regex #"([^"]*)"\)`).FindAllStringSubmatch(protected[0], -1) {
		res = append(res, regexp.MustCompile(m[1]))
	}
	matches := func(p string) bool {
		for _, re := range res {
			if re.MatchString(p) {
				return true
			}
		}
		return false
	}
	for _, top := range []string{"/w", "/w/a/b"} {
		for _, name := range []string{".git", ".agents", ".codex", ".aws"} {
			p := top + "/" + name
			for _, w := range []string{`(literal "` + p + `")`, `(subpath "` + p + `")`} {
				if !strings.Contains(protected[0], w) {
					t.Errorf("the protected rule does not name %s", w)
				}
			}
			upper := top + "/" + strings.ToUpper(name)
			if !matches(upper) || !matches(upper+"/x") {
				t.Errorf("%s is not refused in another letter case", upper)
			}
			if matches(p + "ignore") {
				t.Errorf("%signore is refused", p)
			}
		}
	}
	stay := rulesFor(b, "(deny file-write-unlink (require-any")
	if len(stay) != 1 {
		t.Fatalf("stay-in-place rule: got %d", len(stay))
	}
	for _, p := range []string{"/w", "/w/a", "/w/a/b", "/s/seat", "/l/auth.json"} {
		if !strings.Contains(stay[0], `(literal "`+p+`")`) {
			t.Errorf("%s can be removed or renamed", p)
		}
	}
	if len(rulesFor(b, "(deny file-write-create file-write-unlink file-write-mode")) != 1 {
		t.Error("the login file is not limited to its contents")
	}
	if len(rulesFor(b, "(deny system-fcntl (fcntl-command 80 110))")) != 1 {
		t.Error("the two fcntl calls are not refused")
	}
}

func TestWriteBlockGitRules(t *testing.T) {
	t.Parallel()
	b := mustBlock(t, ruleWith([]api.ScopeEntry{{Path: "/w", Folder: true}}, "/w/.git", "", ""))
	link := rulesFor(b, "(deny file-write-create (require-all (vnode-type SYMLINK)")
	if len(link) != 1 || !strings.Contains(link[0], `(subpath "/w/.git/objects")`) || !strings.Contains(link[0], `(literal "/w/.git/index")`) {
		t.Errorf("no symlink refusal at the granted names: %v", link)
	}
	stay := rulesFor(b, "(deny file-write-unlink (require-any")
	for _, p := range []string{"/w/.git", "/w/.git/objects", "/w/.git/refs", "/w/.git/logs"} {
		if len(stay) != 1 || !strings.Contains(stay[0], `(literal "`+p+`")`) {
			t.Errorf("%s can be removed or renamed", p)
		}
	}
	if len(stay) == 1 && strings.Contains(stay[0], `(literal "/w/.git/index")`) {
		t.Error("a granted git file is held in place, so git cannot replace it")
	}
}

func TestWriteBlockPathSafety(t *testing.T) {
	t.Parallel()
	base := func() writeRule {
		return ruleWith([]api.ScopeEntry{{Path: "/w", Folder: true}}, "/w/.git", "/s/seat", "/l/auth.json")
	}
	mustBlock(t, base())
	sources := map[string]func(*writeRule, string){
		"entry":        func(r *writeRule, p string) { r.Scope.Entries[0].Path = p },
		"harness home": func(r *writeRule, p string) { r.HarnessHome = p },
		"handoff":      func(r *writeRule, p string) { r.HandoffDir = p },
		"login file":   func(r *writeRule, p string) { r.LoginFile = p },
		"git folder":   func(r *writeRule, p string) { r.Scope.GitDir = p },
	}
	for name, set := range sources {
		for _, bad := range []string{`/w/a"b`, `/w/a\b`, "/w/a\nb", "/w/a\x7fb", "/w/a\x01b", "relative/path"} {
			r := base()
			set(&r, bad)
			if b, err := writeBlock(r); err == nil || b != "" {
				t.Errorf("%s %q: rendered, err %v", name, bad, err)
			}
		}
	}
}
