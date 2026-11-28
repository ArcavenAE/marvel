package bus

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/requiretool"
)

func baseSpec() Spec {
	return Spec{
		Domain:   "kinu",
		Listen:   "127.0.0.1:4222",
		StoreDir: "/state/nats",
		// Attached mirrors the Manager's default (an enrolled cluster that
		// never issued a disconnect renders the leaf); the detached case is
		// exercised where it matters.
		LeafAttached: true,
		Admin:        User{Name: AdminUser, Password: "adminpw"},
		Teams: []TeamUser{
			{Workspace: "example", Team: "ops", Password: "opspw", GlobalRoles: []RoleUser{{Role: "supervisor", Password: "suppw"}}},
			{Workspace: "example", Team: "fleet", Password: "fleetpw"},
		},
	}
}

func TestMonitorAddr(t *testing.T) {
	t.Parallel()
	got, err := MonitorAddr("0.0.0.0:4222")
	if err != nil || got != "127.0.0.1:8222" {
		t.Errorf("MonitorAddr = %q, %v; want loopback at listen+4000", got, err)
	}
	// A high listen port whose +4000 monitor would overflow 65535 relocates
	// the monitor port the same distance below instead of refusing, so a high
	// OS ephemeral or configured port still renders (finding-047 recurrence).
	if got, err := MonitorAddr("127.0.0.1:65000"); err != nil || got != "127.0.0.1:61000" {
		t.Errorf("MonitorAddr(65000) = %q, %v; want relocated below to 127.0.0.1:61000", got, err)
	}
	if _, err := MonitorAddr("127.0.0.1:70000"); err == nil {
		t.Error("out-of-range port was accepted")
	}
	if _, err := MonitorAddr("4222"); err == nil {
		t.Error("bare port was accepted")
	}
}

func TestRenderConfLeafBlockOnlyWithHubAndSeed(t *testing.T) {
	t.Parallel()
	s := baseSpec()
	conf, err := RenderConf(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"listen: 127.0.0.1:4222", "http: 127.0.0.1:8222", `store_dir: "/state/nats/store"`, "domain: kinu", `include "authorization.conf"`} {
		if !strings.Contains(conf, want) {
			t.Errorf("conf missing %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "leafnodes") {
		t.Error("local-only cluster rendered a leafnodes block")
	}

	s.HubURL = "nats-leaf://192.0.2.110:7442"
	conf, _ = RenderConf(s)
	if strings.Contains(conf, "leafnodes") {
		t.Error("hub with no seed rendered a leafnodes block; it must start local-only and say so")
	}

	s.LeafSeed = true
	conf, _ = RenderConf(s)
	if !strings.Contains(conf, `urls: ["nats-leaf://192.0.2.110:7442"], nkey: $DIRECTOR_LEAF_NKEY }`) {
		t.Errorf("leaf remote not rendered with an unquoted whole-value nkey variable:\n%s", conf)
	}
	if strings.Contains(conf, `"$DIRECTOR_LEAF_NKEY"`) {
		t.Error("nkey variable is quoted; nats-server would take it literally")
	}

	// Disconnected: hub and seed both present, but the operator detached the
	// leaf, so the block drops while the seed stays enrolled (aae-orc-ct0l4).
	s.LeafAttached = false
	conf, _ = RenderConf(s)
	if strings.Contains(conf, "leafnodes") {
		t.Error("a detached leaf rendered a leafnodes block; disconnect must drop it")
	}
}

func TestRenderConfRejectsBadDomain(t *testing.T) {
	t.Parallel()
	s := baseSpec()
	s.Domain = "my.cluster"
	if _, err := RenderConf(s); err == nil || !strings.Contains(err.Error(), `"."`) {
		t.Errorf("bad domain accepted or byte not named: %v", err)
	}
}

func TestRenderAuthConfinesTeamsAndGrantsSupervisorOnlyWithHub(t *testing.T) {
	t.Parallel()
	s := baseSpec()
	auth, err := RenderAuth(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`user: marvel_admin, password: "adminpw"`,
		`user: ops, password: "opspw"`,
		`"agent.example.ops.>"`, `"agent.example.broadcast"`, `"agent.audit"`, `"$JS.API.>"`, `"$KV.AGENT_STATE.>"`, `"_INBOX.>"`,
		`user: fleet, password: "fleetpw"`, `"agent.example.fleet.>"`,
	} {
		if !strings.Contains(auth, want) {
			t.Errorf("auth missing %q:\n%s", want, auth)
		}
	}
	if strings.Contains(auth, "global.") {
		t.Error("local-only cluster granted global subjects")
	}
	// fleet must not see ops's subtree and vice versa: each own-subject appears
	// exactly twice (publish and subscribe of its own user).
	if n := strings.Count(auth, `"agent.example.ops.>"`); n != 2 {
		t.Errorf("ops subtree appears %d times, want 2 (its own publish and subscribe only)", n)
	}

	s.HubURL = "nats-leaf://h:7442"
	auth, _ = RenderAuth(s)
	if !strings.Contains(auth, `"global.director.inbox"`) || !strings.Contains(auth, `"$JS.global.API.>"`) || !strings.Contains(auth, `"global.kinu.>"`) {
		t.Errorf("supervisor team lacks global grants with a hub:\n%s", auth)
	}
	// Any supervisor may publish to every cluster's supervisor inbox
	// (director#155, operator-granted).
	if !strings.Contains(auth, `"global.*.supervisor.inbox"`) {
		t.Errorf("supervisor team lacks publish on every cluster's supervisor inbox:\n%s", auth)
	}
	// Four for the team user and four for the supervisor user (Stage 2 is
	// additive, so both carry global subjects); none for the ordinary team.
	if n := strings.Count(auth, "global."); n != 8 {
		t.Errorf("global subjects appear %d times, want 8 (the supervisor team's two users only)", n)
	}
}

// TestDeclaredPrincipalsNonSupervisorHasNoGlobalSubject is the negative half
// of the supervisor grants: with a hub configured, a team without the
// Supervisor flag gets no global subject to publish or subscribe, so widening
// the supervisor set (director#155) cannot leak cross-cluster reach to an
// ordinary team.
func TestDeclaredPrincipalsNonSupervisorHasNoGlobalSubject(t *testing.T) {
	t.Parallel()
	s := baseSpec()
	s.HubURL = "nats-leaf://h:7442"
	ps, err := DeclaredPrincipals(s)
	if err != nil {
		t.Fatal(err)
	}
	var sawSup, sawFleet bool
	for _, p := range ps {
		switch p.Team {
		case "ops":
			sawSup = true
			if !slices.Contains(p.Publish, "global.*.supervisor.inbox") {
				t.Errorf("supervisor team ops publish = %v, want global.*.supervisor.inbox", p.Publish)
			}
		case "fleet":
			sawFleet = true
			for _, subj := range append(append([]string{}, p.Publish...), p.Subscribe...) {
				if strings.HasPrefix(subj, "global.") || strings.HasPrefix(subj, "$JS.global.") {
					t.Errorf("non-supervisor team fleet holds global subject %q", subj)
				}
			}
		}
	}
	if !sawSup || !sawFleet {
		t.Fatalf("principals missing a team: supervisor=%v fleet=%v", sawSup, sawFleet)
	}
}

func TestRenderAuthRefusesDuplicateTeamAcrossWorkspaces(t *testing.T) {
	t.Parallel()
	s := baseSpec()
	s.Teams = append(s.Teams, TeamUser{Workspace: "other", Team: "ops", Password: "x"})
	_, err := RenderAuth(s)
	if err == nil || !strings.Contains(err.Error(), `"ops"`) || !strings.Contains(err.Error(), `"other"`) {
		t.Errorf("duplicate team not refused naming both: %v", err)
	}
	s = baseSpec()
	s.Teams[0].Team = "ops.team"
	if _, err := RenderAuth(s); err == nil {
		t.Error("team name outside the token class was accepted")
	}
}

func TestWriteFilesModesAndNoRewriteWhenUnchanged(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "nats")
	changed, err := WriteFiles(dir, "conf-a", "auth-a")
	if err != nil || !changed {
		t.Fatalf("first write: changed=%v err=%v", changed, err)
	}
	for _, name := range []string{ConfName, AuthName} {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %o, want 0600", name, st.Mode().Perm())
		}
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %o, want 0700", st.Mode().Perm())
	}
	changed, err = WriteFiles(dir, "conf-a", "auth-a")
	if err != nil || changed {
		t.Errorf("unchanged content reported changed=%v err=%v", changed, err)
	}
	changed, _ = WriteFiles(dir, "conf-a", "auth-b")
	if !changed {
		t.Error("changed auth not reported")
	}
}

type teams []api.Team

func (t teams) ListTeams() []api.Team { return t }

type countingReloader struct{ n int }

func (c *countingReloader) Reload() error { c.n++; return nil }

func TestManagerRegenerateKeepsPasswordsDropsRemovedAndReloadsOnChange(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "nats")
	rb := config.ResolvedBus{Managed: true, Listen: "127.0.0.1:4222", StoreDir: dir, HubURL: "nats-leaf://h:7442"}
	live := &teams{
		{Name: "ops", Workspace: "example", Roles: []api.Role{{Name: "supervisor"}}},
		{Name: "fleet", Workspace: "example"},
	}
	seed := false
	m, err := NewManager(dir, "kinu", rb, live, func() bool { return seed })
	if err != nil {
		t.Fatal(err)
	}
	m.verify = noBroker
	rl := &countingReloader{}
	m.Reloader = rl

	if changed, err := m.Regenerate(); err != nil || !changed {
		t.Fatalf("first regenerate: changed=%v err=%v", changed, err)
	}
	if rl.n != 1 {
		t.Errorf("reload count after first render = %d, want 1", rl.n)
	}
	opsPw, ok := m.TeamPassword("ops")
	if !ok || opsPw == "" {
		t.Fatal("ops has no minted password")
	}
	auth, _ := os.ReadFile(filepath.Join(dir, AuthName))
	if !strings.Contains(string(auth), opsPw) {
		t.Error("minted password not in the auth file")
	}
	if conf, _ := os.ReadFile(filepath.Join(dir, ConfName)); strings.Contains(string(conf), "leafnodes") {
		t.Error("leaf block rendered with no seed")
	}

	// No change: no rewrite, no reload.
	if changed, _ := m.Regenerate(); changed || rl.n != 1 {
		t.Errorf("no-op regenerate changed=%v reloads=%d", changed, rl.n)
	}

	// The seed appears: the leaf block renders, ops keeps its password.
	seed = true
	if changed, _ := m.Regenerate(); !changed {
		t.Error("seed appearing did not change the conf")
	}
	if conf, _ := os.ReadFile(filepath.Join(dir, ConfName)); !strings.Contains(string(conf), "nkey: $DIRECTOR_LEAF_NKEY") {
		t.Error("leaf block missing after the seed appeared")
	}
	if pw, _ := m.TeamPassword("ops"); pw != opsPw {
		t.Error("ops password changed across regenerations; a running session's credential would break")
	}

	// fleet is removed: its user and password go, which is revocation.
	*live = (*live)[:1]
	if changed, _ := m.Regenerate(); !changed {
		t.Error("removing a team did not change the auth file")
	}
	if _, ok := m.TeamPassword("fleet"); ok {
		t.Error("removed team still has a password in memory")
	}
	auth, _ = os.ReadFile(filepath.Join(dir, AuthName))
	if strings.Contains(string(auth), "user: fleet") {
		t.Error("removed team still in the auth file")
	}
	if rl.n != 3 {
		t.Errorf("reload count = %d, want 3 (one per change)", rl.n)
	}
}

func TestManagerSetLeafAttachedTogglesBlockPersistsAndReloads(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "nats")
	rb := config.ResolvedBus{Managed: true, Listen: "127.0.0.1:4222", StoreDir: dir, HubURL: "nats-leaf://h:7442"}
	m, err := NewManager(dir, "kinu", rb, teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	rl := &countingReloader{}
	m.Reloader = rl

	hasLeaf := func() bool {
		body, _ := os.ReadFile(filepath.Join(dir, ConfName))
		return strings.Contains(string(body), "leafnodes")
	}

	// Enrolled and attached by default: the first render carries the leaf.
	if _, err := m.Regenerate(); err != nil {
		t.Fatal(err)
	}
	if !m.LeafAttached() || !hasLeaf() {
		t.Fatalf("default state is not attached-with-block (attached=%v hasLeaf=%v)", m.LeafAttached(), hasLeaf())
	}
	base := rl.n

	// Disconnect: block drops, broker reloads (no bounce here to bounce), the
	// decision persists to disk.
	changed, err := m.SetLeafAttached(false)
	if err != nil || !changed {
		t.Fatalf("disconnect: changed=%v err=%v", changed, err)
	}
	if m.LeafAttached() || hasLeaf() {
		t.Error("disconnect left the leaf block rendered")
	}
	if rl.n != base+1 {
		t.Errorf("disconnect reloads = %d, want %d", rl.n, base+1)
	}
	if body, _ := os.ReadFile(filepath.Join(dir, LeafStateName)); strings.TrimSpace(string(body)) != "false" {
		t.Errorf("disconnect not persisted: %q", body)
	}

	// Idempotent: disconnecting again changes nothing and does not reload.
	if changed, err := m.SetLeafAttached(false); err != nil || changed {
		t.Errorf("second disconnect: changed=%v err=%v", changed, err)
	}
	if rl.n != base+1 {
		t.Errorf("idempotent disconnect reloaded: %d", rl.n)
	}

	// Reconnect: block returns, broker reloads, no re-enrollment needed.
	if changed, err := m.SetLeafAttached(true); err != nil || !changed {
		t.Fatalf("reconnect: changed=%v err=%v", changed, err)
	}
	if !hasLeaf() {
		t.Error("reconnect did not render the leaf block")
	}
	if rl.n != base+2 {
		t.Errorf("reconnect reloads = %d, want %d", rl.n, base+2)
	}

	// The decision survives a daemon restart: a disconnect persists so a
	// rebuilt Manager renders local-only until an explicit reconnect.
	if _, err := m.SetLeafAttached(false); err != nil {
		t.Fatal(err)
	}
	m2, err := NewManager(dir, "kinu", rb, teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if m2.LeafAttached() {
		t.Error("rebuilt Manager forgot the persisted disconnect")
	}
	if _, err := m2.Render(); err != nil {
		t.Fatal(err)
	}
	if hasLeaf() {
		t.Error("rebuilt Manager rendered the leaf block despite a persisted disconnect")
	}
}

// TestRenderedConfPassesNatsServerCheck feeds the rendered files to a real
// nats-server -t when one is on PATH: the renderer's contract is with that
// parser, not with this package's idea of it. Skipped without the binary.
func TestRenderedConfPassesNatsServerCheck(t *testing.T) {
	t.Parallel()
	ns := requiretool.Path(t, "nats-server")
	dir := filepath.Join(t.TempDir(), "nats")
	s := baseSpec()
	s.StoreDir = dir
	s.HubURL = "nats-leaf://192.0.2.110:7442"
	s.LeafSeed = true
	conf, err := RenderConf(s)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := RenderAuth(s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFiles(dir, conf, auth); err != nil {
		t.Fatal(err)
	}
	confPath := filepath.Join(dir, ConfName)

	// With a real-shaped user seed in the variable, the config checks clean.
	// nats-server validates the seed's encoding at parse time, so a fake
	// string would fail on the value rather than prove the conf.
	kp, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	seed, err := kp.Seed()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(ns, "-t", "-c", confPath)
	cmd.Env = append(os.Environ(), LeafSeedEnv+"="+string(seed))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("nats-server -t rejected the rendered conf: %v\n%s\n--- conf ---\n%s\n--- auth ---\n%s", err, out, conf, auth)
	}
	// Without it, the server refuses loudly, which is the safe direction.
	cmd = exec.Command(ns, "-t", "-c", confPath)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("nats-server -t accepted the conf with %s unset; it should refuse:\n%s", LeafSeedEnv, out)
	}
}

func TestAdoptedGivesURLAndNoCredential(t *testing.T) {
	t.Parallel()
	a := NewAdopted(config.ResolvedBus{Mode: "adopted", Class: "message-bus", Provider: "nats-server", URL: "nats://127.0.0.1:4222"})
	if a.URL() != "nats://127.0.0.1:4222" {
		t.Errorf("URL = %q", a.URL())
	}
	if a.Bus().Mode != "adopted" {
		t.Errorf("adopted provider lost its record: %+v", a.Bus())
	}
	if _, _, ok := a.Credential("ops", "worker"); ok {
		t.Error("adopted broker handed out a credential")
	}
}

func TestManagerCredentialIsTeamNameAndMintedPassword(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "nats")
	rb := config.ResolvedBus{Managed: true, Listen: "127.0.0.1:4222", URL: "nats://127.0.0.1:4222", StoreDir: dir}
	m, err := NewManager(dir, "kinu", rb, teams{{Name: "ops", Workspace: "acme"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.URL() != "nats://127.0.0.1:4222" {
		t.Errorf("URL = %q", m.URL())
	}
	if _, _, ok := m.Credential("ops", "worker"); ok {
		t.Error("credential available before the team was rendered")
	}
	if _, err := m.Regenerate(); err != nil {
		t.Fatal(err)
	}
	user, pw, ok := m.Credential("ops", "worker")
	if !ok || user != "ops" || pw == "" {
		t.Fatalf("Credential(ops, worker) = %q %q %v", user, pw, ok)
	}
	if got, _ := m.TeamPassword("ops"); got != pw {
		t.Error("Credential password differs from TeamPassword")
	}
	// A seat that launched as the team user is restored by name, whichever user
	// Credential names later.
	if got, ok := m.PasswordFor("ops"); !ok || got != pw {
		t.Errorf("PasswordFor(ops) = %v, %v; want the team password", got != "", ok)
	}
	if _, ok := m.PasswordFor("nobody"); ok {
		t.Error("PasswordFor named a password for a user that was never rendered")
	}
	if _, _, ok := m.Credential("nobody", "worker"); ok {
		t.Error("credential for an unapplied team")
	}
}

// Guard: a stored hash of a bus password is safe unsalted only while the
// password is random and long. NewPassword is the one mint (manager.go calls
// it for the team, seat and role users): 32 bytes from crypto/rand, so 256
// bits. S2 stores sha256 of these passwords at rest.
func TestNewPasswordIs256RandomBits(t *testing.T) {
	a, err := NewPassword()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewPassword()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(a)
	if err != nil {
		t.Fatalf("password is not URL-safe base64: %v", err)
	}
	if len(raw) < 16 {
		t.Errorf("password carries %d bytes, want at least 16 (128 bits); it has 32", len(raw))
	}
	if a == b {
		t.Error("two minted passwords are equal")
	}
}
