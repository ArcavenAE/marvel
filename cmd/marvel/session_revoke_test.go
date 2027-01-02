package main

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// The operator is told the command that replaces the seat, and what a revoke
// does to a role that is health checked by its heartbeat.
func TestRevokeNoticeNamesTheShiftCommandAndTheHealthcheck(t *testing.T) {
	t.Setenv("HOME", "/srv/made-up-user")
	t.Setenv("MARVEL_HOME", "")
	got := revokeNotice(daemonrpc.SessionRevokeResult{SessionKey: "ws/squad-worker-g1-0", Team: "ws/squad"})
	for _, want := range []string{
		"marvel shift ws/squad --session ws/squad-worker-g1-0 --no-handoff",
		"heartbeat healthcheck",
		"restart policy",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("notice = %q, want it to contain %q", got, want)
		}
	}
}

// The printed shift command keeps the target flags and a resolvable marvel
// home. Implicit SSH authentication requires the environment described in the
// user guide.
func TestRevokeNoticeShiftCommandKeepsTheTarget(t *testing.T) {
	const base = "marvel shift ws/squad --session ws/squad-worker-g1-0 --no-handoff"
	for name, c := range map[string]struct {
		ownHome                   bool
		cluster, socket, identity string
		// want is what follows base; DEFAULT is the default socket of the
		// home in effect and HOMEDIR that marvel home.
		want string
	}{
		"nothing given":            {want: " --socket DEFAULT --marvel-home HOMEDIR"},
		"a marvel home":            {ownHome: true, want: " --socket DEFAULT --marvel-home HOMEDIR"},
		"a marvel home and a name": {ownHome: true, cluster: "lab", want: " --cluster lab --marvel-home HOMEDIR"},
		"a cluster":                {cluster: "lab", want: " --cluster lab --marvel-home HOMEDIR"},
		"a socket":                 {socket: "/tmp/a dir/m.sock", want: " --socket '/tmp/a dir/m.sock' --marvel-home HOMEDIR"},
		"an identity":              {cluster: "lab", identity: "/keys/it's", want: ` --cluster lab --marvel-home HOMEDIR --identity '/keys/it'\''s'`},
	} {
		t.Run(name, func(t *testing.T) {
			// Short made-up paths, so each home's socket fits.
			const user = "/srv/made-up-user"
			home, named := "", user+"/.marvel"
			if c.ownHome {
				// Short, so its socket fits; nothing is written under it.
				home = "/srv/made-up-marvel-home"
				named = home
			}
			t.Setenv("HOME", user)
			t.Setenv("MARVEL_SOCKET", "")
			t.Setenv("MARVEL_HOME", home)
			was := []string{clusterName, socketPath, identityPath}
			t.Cleanup(func() { clusterName, socketPath, identityPath = was[0], was[1], was[2] })
			clusterName, socketPath, identityPath = c.cluster, c.socket, c.identity
			want := base + strings.NewReplacer("DEFAULT", config.ResolveSocket(), "HOMEDIR", named).Replace(c.want) + "\n"

			got := revokeNotice(daemonrpc.SessionRevokeResult{SessionKey: "ws/squad-worker-g1-0", Team: "ws/squad", State: "running"})

			if !strings.Contains(got, want) {
				t.Errorf("notice = %q, want it to contain %q", got, want)
			}
		})
	}
}

// The notice says only what holds for the record.
func TestRevokeNoticeSaysOnlyWhatHoldsForTheRecord(t *testing.T) {
	t.Setenv("HOME", "/srv/made-up-user")
	t.Setenv("MARVEL_HOME", "")
	note := func(state, noReplace string) string {
		return revokeNotice(daemonrpc.SessionRevokeResult{SessionKey: "ws/a-0", Team: "ws/squad", State: state, NoReplace: noReplace})
	}
	if got := note("running", ""); !strings.Contains(got, "keeps running") || !strings.Contains(got, "marvel shift ws/squad") {
		t.Errorf("ordinary seat: notice = %q", got)
	}
	for _, state := range []string{"failed", "ending", "pending"} {
		got := note(state, "the session is not a live seat to replace")
		if strings.Contains(got, "keeps running") || strings.Contains(got, "marvel shift ws/") || !strings.Contains(got, state) {
			t.Errorf("%s: notice = %q, want the state, no \"keeps running\" and no shift line", state, got)
		}
	}
}

// The help and the notice say what a revoke leaves in place.
func TestRevokeSaysBrokerTokensLast(t *testing.T) {
	const want = "broker tokens the seat already holds last until their own end"
	long := sessionCmd().Commands()[0].Long
	notice := revokeNotice(daemonrpc.SessionRevokeResult{SessionKey: "ws/a-0", Team: "ws/squad", State: "running"})
	for name, text := range map[string]string{"help": long, "notice": notice} {
		if !strings.Contains(strings.Join(strings.Fields(text), " "), want) {
			t.Errorf("%s does not say %q", name, want)
		}
	}
}

// A home given by flag over an exported one is named, also when it is the usual
// one: pasted into the same shell, the line would otherwise read the exported
// home's clusters.
func TestRevokeNoticeNamesTheUsualHomeGivenOverAnExportedOne(t *testing.T) {
	const user = "/srv/made-up-user"
	t.Setenv("HOME", user)
	t.Setenv("MARVEL_SOCKET", "")
	t.Setenv("MARVEL_HOME", "/srv/made-up-other-home")
	was := []string{clusterName, socketPath, identityPath}
	t.Cleanup(func() { clusterName, socketPath, identityPath = was[0], was[1], was[2] })
	clusterName, socketPath, identityPath = "lab", "", ""
	if err := applyMarvelHomeFlag([]string{"marvel", "--marvel-home", user + "/.marvel"}); err != nil {
		t.Fatal(err)
	}

	got := revokeNotice(daemonrpc.SessionRevokeResult{SessionKey: "ws/squad-worker-g1-0", Team: "ws/squad", State: "running"})

	if want := "--no-handoff --cluster lab --marvel-home " + user + "/.marvel\n"; !strings.Contains(got, want) {
		t.Errorf("notice = %q, want it to contain %q", got, want)
	}
}

// A resolved home that --marvel-home would refuse suppresses the entire shift
// line.
func TestRevokeNoticePrintsNoShiftLineForAHomeTheFlagRefuses(t *testing.T) {
	t.Setenv("HOME", "/srv/"+strings.Repeat("h", 90))
	t.Setenv("MARVEL_SOCKET", "")
	t.Setenv("MARVEL_HOME", "")
	was := []string{clusterName, socketPath, identityPath}
	t.Cleanup(func() { clusterName, socketPath, identityPath = was[0], was[1], was[2] })
	clusterName, socketPath, identityPath = "", "/tmp/control.sock", ""

	got := revokeNotice(daemonrpc.SessionRevokeResult{SessionKey: "ws/squad-worker-g1-0", Team: "ws/squad", State: "running"})

	if strings.Contains(got, "to replace the seat: marvel shift") {
		t.Errorf("notice = %q, want no shift line", got)
	}
	for _, want := range []string{"replacement command not printed:", "socket path is 119 bytes"} {
		if !strings.Contains(got, want) {
			t.Errorf("notice = %q, want it to contain %q", got, want)
		}
	}
}
