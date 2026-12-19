package view

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// gitSubcommands are the subcommands gitIn runs. None of them makes a
// commit: signedCommit is the one path that does.
var gitSubcommands = map[string]bool{"init": true, "add": true, "config": true, "rev-parse": true}

// signingSetting matches a config key that changes how a commit is signed.
var signingSetting = regexp.MustCompile(`(?i)^(gpg\.|commit\.gpgsign|tag\.gpgsign|user\.signingkey)`)

// checkGitArgs refuses an argument list that could make a commit outside
// signedCommit or change how one is signed: a subcommand off the list, a
// config override on the command line, or a signing setting.
func checkGitArgs(args []string) error {
	if len(args) == 0 || !gitSubcommands[args[0]] {
		return fmt.Errorf("git %q: not a subcommand these tests run", args)
	}
	for _, a := range args {
		if a == "-c" || a == "-C" || strings.HasPrefix(a, "--config-env") {
			return fmt.Errorf("git %q: %s is refused here", args, a)
		}
	}
	if args[0] == "config" {
		for _, a := range args[1:] {
			if signingSetting.MatchString(a) {
				return fmt.Errorf("git %q: only runSigningKey sets how commits are signed", args)
			}
		}
	}
	return nil
}

// runGit is the one place these tests start git. git reads no global or
// system config and no ssh agent, so nothing the host or a seat configured
// can sign a commit; the fixture repository's own config names the run's key
// (runSigningKey).
func runGit(dir string, extraEnv []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var env []string
	for _, kv := range cleanGitEnv() {
		if !strings.HasPrefix(kv, "SSH_AUTH_SOCK=") {
			env = append(env, kv)
		}
	}
	env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	cmd.Env = append(env, extraEnv...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// gitIn runs a checked git command in dir and fails the test on error.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if err := checkGitArgs(args); err != nil {
		t.Fatal(err)
	}
	out, err := runGit(dir, nil, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// gitTry runs a checked git command in dir with extra environment and
// returns its error, for a test that expects git to fail.
func gitTry(t *testing.T, dir string, extraEnv []string, args ...string) (string, error) {
	t.Helper()
	if err := checkGitArgs(args); err != nil {
		t.Fatal(err)
	}
	return runGit(dir, extraEnv, args...)
}

// mustRunGit runs git unchecked, for the two helpers that commit and set the
// signing config, and fails the test on error.
func mustRunGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := runGit(dir, nil, args...); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// commitPayload writes payload files that name commit n and commits them.
func commitPayload(t *testing.T, repo string, n int) string {
	t.Helper()
	deep := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(deep, "payload"), filepath.Join(repo, "top")} {
		if err := os.WriteFile(f, []byte(fmt.Sprintf("payload-%d", n)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, repo, "add", "-A")
	signedCommit(t, repo, fmt.Sprintf("commit %d", n))
	return gitIn(t, repo, "rev-parse", "HEAD")
}

// signedCommit commits what is staged in repo, signed with the run's key, and
// fails the test unless the signature verifies against that key alone. These
// tests read commit history, so they commit; a test may not write an
// unsigned commit or sign with the host's config or a seat's key.
func signedCommit(t *testing.T, repo, msg string) {
	t.Helper()
	mustRunGit(t, repo, "commit", "-S", "-q", "-m", msg)
	mustRunGit(t, repo, "verify-commit", "HEAD")
}

// runSigningKey makes a throwaway ed25519 key in a temp dir and sets repo's
// own config to sign every commit with it and to trust only it.
func runSigningKey(t *testing.T, repo string) {
	t.Helper()
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen is not on PATH")
	}
	key := filepath.Join(t.TempDir(), "key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "view-test", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	signers := key + ".signers"
	if err := os.WriteFile(signers, []byte("t@example.com "+string(pub)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, kv := range [][2]string{
		{"gpg.format", "ssh"},
		{"commit.gpgsign", "true"},
		{"user.signingkey", key},
		{"gpg.ssh.allowedSignersFile", signers},
	} {
		mustRunGit(t, repo, "config", kv[0], kv[1])
	}
}

func realViewFixture(t *testing.T) (repo string, b *Builder) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	repo = filepath.Join(t.TempDir(), "origin")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "init", "-q", "-b", "main")
	runSigningKey(t, repo)
	root := t.TempDir()
	b = New(filepath.Join(root, "views", "ws", "seat", "repo"), repo, "main", ExecGit{})
	// The trees are read-only; restore write so TempDir can remove them.
	t.Cleanup(func() { _ = forceRemove(b.Dir) })
	return repo, b
}

// The reader loop of probe H6b: a reader resolving a path through cur while
// the view swaps twenty times never sees a torn or wrong file: every read
// returns the payload of some commit, whole.
//
// A lookup can fail for an instant while rename(2) replaces the symlink. On
// macOS 26.5 (Darwin 25.5) a bare reader loop against a symlink swapped as fast
// as possible, with no marvel code in it, failed about 1 read in 100 with
// EINVAL, and about 1 in 100,000 here at twenty swaps. RENAME_SWAP cut the
// bare-loop rate to about 1 in 100,000 and did not remove it. So this test
// holds the content to zero errors and bounds the transient lookup failures
// at 0.1% of reads, and logs the count. Production swaps are minutes apart.
func TestRealGitReaderSeesNoTornFileDuringSwaps(t *testing.T) {
	repo, b := realViewFixture(t)
	// payloads maps each commit id to the payload that commit holds. The
	// writer adds a commit before it refreshes onto it, so a reader that sees
	// a tree finds its commit here.
	var pmu sync.Mutex
	payloads := map[string]string{}
	record := func(n int) {
		sha := commitPayload(t, repo, n)
		pmu.Lock()
		payloads[sha] = fmt.Sprintf("payload-%d", n)
		pmu.Unlock()
	}
	record(0)
	if _, err := b.Refresh(context.Background()); err != nil {
		t.Fatalf("first Refresh: %v", err)
	}

	const swaps = 20
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var problems []string
	note := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if len(problems) < 5 {
			problems = append(problems, fmt.Sprintf(format, args...))
		}
	}
	var reads, transient int
	// progress mirrors reads for the writer, which paces the swaps on it.
	var progress atomic.Int64
	// check reads one file through cur and classifies the outcome.
	check := func(rel string, valid func(string) bool) {
		got, err := os.ReadFile(filepath.Join(b.Dir, "cur", rel))
		switch {
		case err != nil && (errors.Is(err, syscall.EINVAL) || errors.Is(err, fs.ErrNotExist)):
			transient++
		case err != nil:
			note("%s: %v", rel, err)
		case !valid(string(got)):
			note("%s: torn or wrong content %q", rel, got)
		}
		reads++
		progress.Store(int64(reads))
	}
	isPayload := func(s string) bool {
		var n int
		_, err := fmt.Sscanf(s, "payload-%d", &n)
		return err == nil && n >= 0 && n <= swaps && s == fmt.Sprintf("payload-%d", n)
	}
	isSHA := func(s string) bool {
		pmu.Lock()
		defer pmu.Unlock()
		_, known := payloads[strings.TrimSpace(s)]
		return known
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			check(filepath.Join("a", "b", "payload"), isPayload)
			check("top", isPayload)
			check("VIEW_SHA", isSHA)
		}
	}()

	// The 0.1% bar is a ratio, so it needs reads to divide by. A reader starved
	// of CPU on a memory-bound host makes only a few thousand reads in the time
	// the swaps take, and then three lookup failures read as 0.1% by themselves.
	// The writer therefore lets the reader make readsPerSwap reads before each
	// swap. The bar stays at 0.1%, and the swaps still run against a live reader.
	const readsPerSwap = 1500
	for n := 1; n <= swaps; n++ {
		for pace := time.Now().Add(60 * time.Second); progress.Load() < int64(n*readsPerSwap); {
			if time.Now().After(pace) {
				t.Fatalf("the reader made %d reads in 60s, want %d before swap %d", progress.Load(), n*readsPerSwap, n)
			}
			time.Sleep(time.Millisecond)
		}
		record(n)
		res, err := b.Refresh(context.Background())
		if err != nil {
			t.Fatalf("Refresh %d: %v", n, err)
		}
		if !res.Changed {
			t.Fatalf("Refresh %d reported no change", n)
		}
	}
	close(stop)
	wg.Wait()

	if len(problems) > 0 {
		t.Fatalf("reader saw %d problem(s) in %d reads, first: %v", len(problems), reads, problems)
	}
	if reads == 0 {
		t.Fatal("the reader never ran")
	}
	// Every tree holds its own commit: VIEW_SHA names the directory it sits
	// in, and the payload is that commit's, not the previous one's.
	trees, err := os.ReadDir(filepath.Join(b.Dir, "trees"))
	if err != nil {
		t.Fatal(err)
	}
	if len(trees) != swaps+1 {
		t.Errorf("trees = %d, want %d, one per commit", len(trees), swaps+1)
	}
	for _, e := range trees {
		root := filepath.Join(b.Dir, "trees", e.Name())
		want, known := payloads[e.Name()]
		if !known {
			t.Errorf("tree %s is not a commit the test made", e.Name())
			continue
		}
		if got := strings.TrimSpace(mustRead(t, filepath.Join(root, "VIEW_SHA"))); got != e.Name() {
			t.Errorf("tree %s: VIEW_SHA = %s, want its own commit", e.Name(), got)
		}
		for _, f := range []string{filepath.Join("a", "b", "payload"), "top"} {
			if got := mustRead(t, filepath.Join(root, f)); got != want {
				t.Errorf("tree %s: %s = %q, want %q", e.Name(), f, got, want)
			}
		}
	}
	t.Logf("%d reads, %d transient lookup failures during %d swaps", reads, transient, swaps)
	if float64(transient) > 0.001*float64(reads) {
		t.Errorf("%d of %d reads failed a lookup, want at most 0.1%%", transient, reads)
	}
}

// Probe H6c: git run inside cur finds no repository, because the view is
// outside any work tree and carries no .git.
func TestRealGitRevParseInsideCurFails(t *testing.T) {
	repo, b := realViewFixture(t)
	commitPayload(t, repo, 0)
	if _, err := b.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	ceiling := []string{"GIT_CEILING_DIRECTORIES=" + filepath.Dir(filepath.Dir(b.Dir))}
	if out, err := gitTry(t, filepath.Join(b.Dir, "cur"), ceiling, "rev-parse", "--git-dir"); err == nil {
		t.Fatalf("git rev-parse succeeded inside the view: %s", out)
	}
}

// Probe H1: a write into a tree directory fails.
func TestRealGitWriteIntoATreeFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	repo, b := realViewFixture(t)
	commitPayload(t, repo, 0)
	if _, err := b.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	cur := filepath.Join(b.Dir, "cur")
	for _, dir := range []string{cur, filepath.Join(cur, "a"), filepath.Join(cur, "a", "b")} {
		if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("x"), 0o644); err == nil {
			t.Errorf("a new file was written into %s", dir)
		}
	}
	if err := os.WriteFile(filepath.Join(cur, "top"), []byte("x"), 0o644); err == nil {
		t.Error("an existing file in the tree was overwritten in place")
	}
	if err := os.Remove(filepath.Join(cur, "top")); err == nil {
		t.Error("a file in the tree was removed")
	}
}

// A commit that holds a VIEW_SHA at its root is refused: the file is marvel's.
func TestRealGitRefusesACommitThatCarriesAVIEWSHA(t *testing.T) {
	repo, b := realViewFixture(t)
	commitPayload(t, repo, 0)
	if err := os.WriteFile(filepath.Join(repo, "VIEW_SHA"), []byte("0000000000000000000000000000000000000000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "-A")
	signedCommit(t, repo, "carries a VIEW_SHA")

	_, err := b.Refresh(context.Background())
	var re *RefreshError
	if !errors.As(err, &re) || re.Step != StepExtract {
		t.Fatalf("Refresh = %v, want an extract refusal", err)
	}
}

// A real commit that holds x -> "." and up -> "x/..": each name is local, but
// up resolves to the tree's parent. Refresh refuses it and leaves no cur.
func TestRealGitRefusesALinkThatPassesThroughAnotherLink(t *testing.T) {
	repo, b := realViewFixture(t)
	commitPayload(t, repo, 0)
	for name, target := range map[string]string{"x": ".", "up": "x/.."} {
		if err := os.Symlink(target, filepath.Join(repo, name)); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, repo, "add", "-A")
	signedCommit(t, repo, "links through links")

	_, err := b.Refresh(context.Background())
	var re *RefreshError
	if !errors.As(err, &re) || re.Step != StepExtract {
		t.Fatalf("Refresh = %v, want an extract refusal", err)
	}
	if _, serr := os.Lstat(filepath.Join(b.Dir, "cur")); serr == nil {
		t.Fatal("a refused refresh left a cur link")
	}
}

// A real commit with x -> "." and up -> "X/..": on a case-insensitive volume
// the second name is the first, so up is the tree's parent. Refresh refuses it.
func TestRealGitRefusesACaseFoldedLinkTarget(t *testing.T) {
	repo, b := realViewFixture(t)
	if !sameName(t, t.TempDir(), "x", "X") {
		t.Skip("this filesystem keeps x and X apart")
	}
	commitPayload(t, repo, 0)
	for name, target := range map[string]string{"x": ".", "up": "X/.."} {
		if err := os.Symlink(target, filepath.Join(repo, name)); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, repo, "add", "-A")
	signedCommit(t, repo, "a link through another spelling")

	_, err := b.Refresh(context.Background())
	var re *RefreshError
	if !errors.As(err, &re) || re.Step != StepExtract {
		t.Fatalf("Refresh = %v, want an extract refusal", err)
	}
	if _, serr := os.Lstat(filepath.Join(b.Dir, "cur")); serr == nil {
		t.Fatal("a refused refresh left a cur link")
	}
}
