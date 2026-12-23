package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/runtime"
)

// The measured contract these encode (codex 0.153.4, 2026-09-15): CODEX_HOME
// relocates the entire state tree, a session run under a fresh one leaves
// exactly one rollout in it, and a private home with no auth.json produces
// 401 on the first model call even for a logged-in operator. So the manager
// must create the directory, link the credential in, and tell the adapter.

func homeManager(t *testing.T) *Manager {
	t.Helper()
	mgr := &Manager{
		store:          api.NewStore(),
		adapters:       runtime.NewRegistry(),
		ProjectionDir:  t.TempDir(),
		HarnessHomeDir: t.TempDir(),
		Events:         events.NewRing(16),
		// A temp directory made by a test is not 0700; the spawn-time check has
		// its own tests (spawn_base_recheck_test.go).
		skipBaseCheck: true,
	}
	m, err := api.ParseManifestBytes([]byte(sessionIDManifest))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := m.Apply(mgr.store); err != nil {
		t.Fatalf("apply: %v", err)
	}
	return mgr
}

func TestCodexLaunchGetsAPrivateHomeAndRecordsIt(t *testing.T) {
	t.Parallel()
	mgr := homeManager(t)
	sess := sessionFor("coder", "codex")

	plan := mgr.planLaunch(sess)

	if sess.HarnessHome == "" {
		t.Fatal("a codex launch should have been given a private harness home")
	}
	if !strings.HasPrefix(sess.HarnessHome, mgr.HarnessHomeDir) {
		t.Errorf("the private home must live under the manager's dir, got %q", sess.HarnessHome)
	}
	if fi, err := os.Stat(sess.HarnessHome); err != nil || !fi.IsDir() {
		t.Errorf("the private home should exist as a directory: %v", err)
	}
	if plan.env["CODEX_HOME"] != sess.HarnessHome {
		t.Errorf("CODEX_HOME should be the recorded home %q, got %q",
			sess.HarnessHome, plan.env["CODEX_HOME"])
	}
}

// Per session key, not per launch: a restart lands back in the same place,
// because the point is separating this agent from the others rather than
// discarding its state between respawns.
func TestPrivateHomeIsStableAcrossRelaunch(t *testing.T) {
	t.Parallel()
	mgr := homeManager(t)
	sess := sessionFor("coder", "codex")

	mgr.planLaunch(sess)
	first := sess.HarnessHome
	mgr.planLaunch(sess)
	second := sess.HarnessHome

	if first == "" || first != second {
		t.Errorf("a relaunch should reuse the same private home, got %q then %q", first, second)
	}
}

// Moving the default base must not move a seat that has a home: the record
// names it, so its codex sessions and history stay where they are (marvel#1142).
func TestRelaunchKeepsTheRecordedHomeAfterTheBaseMoves(t *testing.T) {
	t.Parallel()
	mgr := homeManager(t)
	mgr.socketLimitOverride = 1 << 20 // the temp directory is long; the length rule has its own test
	sess := sessionFor("coder", "codex")
	mgr.planLaunch(sess)
	old := sess.HarnessHome

	mgr.HarnessHomeDir = t.TempDir()
	mgr.planLaunch(sess)

	if old == "" || sess.HarnessHome != old {
		t.Errorf("relaunch moved the home: got %q, want the recorded %q", sess.HarnessHome, old)
	}
}

// shortBase is a homes base with a short path, so a socket under a new home
// there fits.
func shortBase(t *testing.T) string {
	t.Helper()
	base, err := os.MkdirTemp("/private/tmp", "h")
	if err != nil {
		base, err = os.MkdirTemp("/tmp", "h")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	return base
}

// recordHome makes home the recorded codex home of sess, as a launch would have.
func recordHome(t *testing.T, mgr *Manager, sess *api.Session, home string) {
	t.Helper()
	login := t.TempDir()
	t.Setenv("CODEX_HOME", login)
	link := filepath.Join(home, "auth.json")
	if _, err := os.Lstat(link); err == nil {
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(login, "auth.json"), link); err != nil {
		t.Fatal(err)
	}
	if err := mgr.store.PutCodexHome(api.CodexHome{Session: sess.Key(), Login: login, Path: home}); err != nil {
		t.Fatal(err)
	}
}

// A recorded home that is no longer a private directory of this user is not
// followed: the launch computes one under the current base instead.
func TestRelaunchIgnoresARecordedHomeThatIsNotPrivate(t *testing.T) {
	// No t.Parallel: recordHome sets CODEX_HOME for the process.
	mgr := homeManager(t)
	mgr.socketLimitOverride = 1 << 20 // isolate the privacy rule from the length rule
	open := filepath.Join(t.TempDir(), "openhome")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Chmod(open, 0o755); err != nil { // the umask of this package's tests is 0077
		t.Fatal(err)
	}
	sess := sessionFor("coder", "codex")
	recordHome(t, mgr, sess, open)

	mgr.planLaunch(sess)

	if sess.HarnessHome == open || sess.HarnessHome == "" {
		t.Errorf("a group/world-readable recorded home was followed: %q", sess.HarnessHome)
	}
}

// The socket-length rule that decides a new base also decides a recorded home:
// one whose harness socket would pass the unix socket limit is not kept, so a
// relaunch falls back to a home that fits instead of a codex that exits at
// start (aae-orc-pt8k).
func TestRelaunchIgnoresARecordedHomeWhoseSocketCannotFit(t *testing.T) {
	// No t.Parallel: recordHome sets CODEX_HOME for the process.
	mgr := homeManager(t)
	mgr.HarnessHomeDir = shortBase(t) // a new home fits
	long := filepath.Join(t.TempDir(), strings.Repeat("h", 80))
	if err := os.Mkdir(long, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	sess := sessionFor("coder", "codex")
	recordHome(t, mgr, sess, long)

	mgr.planLaunch(sess)

	if sess.HarnessHome == long || sess.HarnessHome == "" {
		t.Errorf("a recorded home with an over-long socket was kept: %q", sess.HarnessHome)
	}
}

// The length rule is exclusive: a socket path of exactly the limit is refused,
// one byte shorter is kept. The edge is measured on the home as handed and
// resolved, the larger of the two, so a /var to /private/var temp directory does
// not move it. A rule off by one would keep a home whose socket codex rejects.
func TestRelaunchSocketLengthEdgeIsExclusive(t *testing.T) {
	// No t.Parallel: recordHome sets CODEX_HOME for the process.
	// Longer than a new home's twelve digits, so a new one fits where this
	// one just does not.
	home := filepath.Join(t.TempDir(), strings.Repeat("e", 40))
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	const socket = "app-server-control/app-server-control.sock"
	edge := 0
	for _, p := range []string{home, resolved} {
		if n := len(filepath.Join(p, socket)); n > edge {
			edge = n
		}
	}
	for name, tc := range map[string]struct {
		limit int
		kept  bool
	}{
		"limit equals the socket length":  {edge, false},
		"limit one byte over the length":  {edge + 1, true},
		"limit one byte under the length": {edge - 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := homeManager(t)
			mgr.socketLimitOverride = tc.limit
			sess := sessionFor("coder", "codex")
			recordHome(t, mgr, sess, home)
			mgr.HarnessHomeDir = shortBase(t) // a new home fits

			mgr.planLaunch(sess)

			if kept := sess.HarnessHome == home; kept != tc.kept {
				t.Errorf("limit %d, socket %d bytes: kept = %v, want %v (home %q)", tc.limit, edge, kept, tc.kept, sess.HarnessHome)
			}
		})
	}
}

// Two sessions must not share a home, or the rollouts mix again and the
// binding this exists to provide is gone.
func TestPrivateHomesAreDistinctPerSession(t *testing.T) {
	t.Parallel()
	mgr := homeManager(t)
	a := sessionFor("coder", "codex")
	b := sessionFor("coder", "codex")
	b.Name = "squad-coder-g1-1"

	mgr.planLaunch(a)
	mgr.planLaunch(b)

	if a.HarnessHome == "" || a.HarnessHome == b.HarnessHome {
		t.Errorf("distinct sessions need distinct homes, got %q and %q", a.HarnessHome, b.HarnessHome)
	}
}

// The credential is SYMLINKED, never copied. A copy would make marvel a
// second holder of bearer authority at a third party, which SOUL section 3
// and ADR-009 put outside the custody boundary.
func TestCredentialIsLinkedNotCopied(t *testing.T) {
	// No t.Parallel: this one sets CODEX_HOME for the process.
	mgr := homeManager(t)
	source := t.TempDir()
	authSrc := filepath.Join(source, "auth.json")
	if err := os.WriteFile(authSrc, []byte(`{"token":"operator-secret"}`), 0o600); err != nil {
		t.Fatalf("seed auth: %v", err)
	}
	t.Setenv("CODEX_HOME", source)

	sess := sessionFor("coder", "codex")
	mgr.planLaunch(sess)

	link := filepath.Join(sess.HarnessHome, "auth.json")
	fi, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("auth.json should have been linked into the private home: %v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("auth.json must be a symlink, not a copy: a copy is custody")
	}
	target, err := os.Readlink(link)
	if err != nil || target != authSrc {
		t.Errorf("the link should point at the operator's own file %q, got %q (%v)", authSrc, target, err)
	}
}

// An operator who has not logged that harness in yet is not a spawn failure.
func TestMissingCredentialDoesNotBlockTheLaunch(t *testing.T) {
	// No t.Parallel: this one sets CODEX_HOME for the process.
	mgr := homeManager(t)
	t.Setenv("CODEX_HOME", t.TempDir()) // exists, but holds no auth.json

	sess := sessionFor("coder", "codex")
	plan := mgr.planLaunch(sess)

	if sess.HarnessHome == "" {
		t.Error("a missing credential should not cost the session its private home")
	}
	if plan.command == "" {
		t.Error("a missing credential should not stop the launch being planned")
	}
	if _, err := os.Readlink(filepath.Join(sess.HarnessHome, "auth.json")); err != nil {
		t.Errorf("the link is made even when the login has no auth.json yet: %v", err)
	}
}

// claude keeps no single relocatable state root, so it must not be handed a
// private home it would half-use.
func TestRuntimesWithoutARelocatableHomeGetNone(t *testing.T) {
	t.Parallel()
	mgr := homeManager(t)
	sess := sessionFor("reviewer", "claude")

	plan := mgr.planLaunch(sess)

	if sess.HarnessHome != "" {
		t.Errorf("claude should share the operator's home, got %q", sess.HarnessHome)
	}
	if _, set := plan.env["CODEX_HOME"]; set {
		t.Error("a claude launch must not carry CODEX_HOME")
	}
}

// config.toml is SEEDED, never linked (marvel#308). The operator's file
// carries project trust that makes the target writable under -s read-only
// (finding-049), an approvals reviewer, and their own director identity. The
// private home gets a file marvel wrote, carrying the codex-ctx hooks and
// none of those keys.
func TestCodexConfigIsSeededNotLinked(t *testing.T) {
	// No t.Parallel: this one sets CODEX_HOME for the process.
	mgr := homeManager(t)
	source := t.TempDir()
	operator := `approvals_reviewer = "auto_review"

[projects."/work/target"]
trust_level = "trusted"

[mcp_servers.director]
command = "/opt/director/bin/director-mcp"

[mcp_servers.director.env]
DIRECTOR_AGENT_ID = "ops/operator"
`
	if err := os.WriteFile(filepath.Join(source, "config.toml"), []byte(operator), 0o600); err != nil {
		t.Fatalf("write operator config: %v", err)
	}
	t.Setenv("CODEX_HOME", source)

	sess := sessionFor("coder", "codex")
	mgr.planLaunch(sess)

	path := filepath.Join(sess.HarnessHome, "config.toml")
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("a codex launch should seed config.toml: %v", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		t.Fatal("config.toml must be marvel's own file, not a link to the operator's")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read seeded config: %v", err)
	}
	got := string(data)
	for _, banned := range []string{"approvals_reviewer", "/work/target", "ops/operator"} {
		if strings.Contains(got, banned) {
			t.Errorf("seeded config carries the operator's %q:\n%s", banned, got)
		}
	}
	for _, want := range []string{"codex-ctx", "SessionStart", "Stop", "PostToolUse", "/opt/director/bin/director-mcp", `"MARVEL_SESSION"`} {
		if !strings.Contains(got, want) {
			t.Errorf("seeded config lacks %q:\n%s", want, got)
		}
	}
}

// A goose seed that cannot be written holds the spawn: the seed carries the
// seat's permission file, and a goose seat without it would run without its
// deny list.
func TestGooseSeedFailureHoldsTheSpawn(t *testing.T) {
	t.Parallel()
	mgr := homeManager(t)
	sess := sessionFor("coder", "goose")
	sess.Runtime.Goose = &api.GooseRuntime{Posture: api.GoosePostureAuto}
	home := mgr.harnessHomeFor(sess.Key())
	if err := os.MkdirAll(filepath.Join(home, "config", "config.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}
	plan := mgr.planLaunch(sess)
	if plan.homeRefusal == "" {
		t.Fatal("a goose seed that could not be written did not hold the spawn")
	}
	if !strings.Contains(plan.homeRefusal, "seeding") {
		t.Errorf("refusal = %q, want it to say the seed failed", plan.homeRefusal)
	}
}

// A codex seed that fails (it needs the installed codex) does not hold the
// spawn: the hold is for a seed whose absence leaves the seat without its rules.
func TestCodexSeedFailureStillLaunches(t *testing.T) {
	// No t.Parallel: this one sets CODEX_HOME for the process.
	mgr := homeManager(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	sess := sessionFor("coder", "codex")
	home := mgr.harnessHomeFor(sess.Key())
	if err := os.MkdirAll(filepath.Join(home, "config.toml"), 0o700); err != nil {
		t.Fatal(err)
	}
	if plan := mgr.planLaunch(sess); plan.homeRefusal != "" {
		t.Errorf("a codex seed failure held the spawn: %s", plan.homeRefusal)
	}
}

// The account key's config home is the login the private home is linked from,
// not the private home, which differs for every session.
func TestPrivateHomeRecordsTheLoginSourceAsTheAccountHome(t *testing.T) {
	// No t.Parallel: this one sets CODEX_HOME for the process.
	mgr := homeManager(t)
	source := t.TempDir()
	t.Setenv("CODEX_HOME", source)

	a := sessionFor("coder", "codex")
	b := sessionFor("coder", "codex")
	b.Name = "squad-coder-g1-1"
	mgr.planLaunch(a)
	mgr.planLaunch(b)

	if a.AccountHome != source || b.AccountHome != source {
		t.Fatalf("account homes = %q and %q, want both %q", a.AccountHome, b.AccountHome, source)
	}
	if a.HarnessHome == b.HarnessHome {
		t.Fatal("test premise broken: the private homes should differ")
	}
	if api.AccountKeyOf(*a) != api.AccountKeyOf(*b) {
		t.Fatalf("two sessions on one login got different account keys")
	}
}

// A relaunch that no longer gets a private home must not keep the previous
// launch's account home.
func TestAccountHomeIsClearedWhenThereIsNoPrivateHome(t *testing.T) {
	t.Parallel()
	mgr := homeManager(t)
	sess := sessionFor("coder", "claude")
	sess.AccountHome = "/stale/home"
	mgr.planLaunch(sess)
	if sess.AccountHome != "" {
		t.Fatalf("account home = %q, want it cleared for a harness with no private home", sess.AccountHome)
	}
}

// The same symlinked seed path holds a goose spawn.
func TestGooseSeedThroughALinkHoldsTheSpawn(t *testing.T) {
	t.Parallel()
	mgr := homeManager(t)
	sess := sessionFor("coder", "goose")
	sess.Runtime.Goose = &api.GooseRuntime{Posture: api.GoosePostureAuto}
	cfgDir := filepath.Join(mgr.harnessHomeFor(sess.Key()), "config")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "elsewhere.yaml")
	if err := os.WriteFile(elsewhere, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(cfgDir, "config.yaml")); err != nil {
		t.Fatal(err)
	}
	if plan := mgr.planLaunch(sess); plan.homeRefusal == "" {
		t.Fatal("a goose seed that went through a link did not hold the spawn")
	}
}

// A credential that cannot be linked in holds the seat, and the ring says so:
// one warning naming the seat and the entry, however often marvel retries.
func TestFailedCredentialLinkHoldsTheSeatAndEmitsOneEvent(t *testing.T) {
	// No t.Parallel: this one sets CODEX_HOME for the process.
	mgr := homeManager(t)
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "auth.json"), []byte(`{"token":"operator-secret"}`), 0o600); err != nil {
		t.Fatalf("seed auth: %v", err)
	}
	t.Setenv("CODEX_HOME", source)

	sess := sessionFor("coder", "codex")
	var home string
	mgr.homeSymlink = func(target, link string) error {
		home = filepath.Dir(link)
		return &os.LinkError{Op: "symlink", Old: target, New: link, Err: os.ErrPermission}
	}

	for range 3 {
		plan := mgr.planLaunch(sess)
		if plan.homeRefusal == "" {
			t.Fatal("a failed link did not hold the seat")
		}
		if err := mgr.refuseHome(sess, plan.homeRefusal, plan.homeRefusalKind); err == nil {
			t.Fatal("the refusal returned no error")
		}
	}
	got := mgr.Events.(*events.Ring).Snapshot(events.Filter{Kind: events.KindSessionHomeLinkFailed}, 10)
	if len(got) != 1 {
		t.Fatalf("want one %s event, got %d: %+v", events.KindSessionHomeLinkFailed, len(got), got)
	}
	ev := got[0]
	if ev.Severity != events.SeverityWarning || ev.Session != sess.Name || ev.Team != sess.Team || ev.Role != sess.Role {
		t.Errorf("event %+v does not name the seat at warning severity", ev)
	}
	if !strings.Contains(ev.Message, "auth.json") {
		t.Errorf("message %q does not name the entry", ev.Message)
	}
	// No field of the event may carry the credential value, the operator's
	// source path or the private-home destination: the ring is read by more
	// people than the daemon log is.
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"operator-secret", source, home, mgr.HarnessHomeDir} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("event %s carries %q", raw, leak)
		}
	}
	if !strings.Contains(ev.Message, "permission denied") {
		t.Errorf("message %q does not carry the unwrapped error", ev.Message)
	}
}
