package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The guard puts the order of the design's checks in one place: the policy read
// first (A1, A2), then the A8 gate, the request bound (I5), the workspace and
// caller (A3, A4), then the string rules of P1. Every refusal writes its audit
// line and emits an event.

func TestCPGuardBoundOfZeroOrLessRefusesBothMethods(t *testing.T) {
	f := newCPFixture(t)
	for _, b := range []int64{0, -1} {
		f.bound = b
		for _, m := range []string{"file.put", "file.get"} {
			_, err := f.guard.Admit(f.call(m, "a.txt"))
			wantCPRefusal(t, err, "I5")
		}
	}
	f.bound = 1
	if _, err := f.guard.Admit(f.call("file.put", "a.txt")); err != nil {
		t.Errorf("a bound of 1 refused: %v", err)
	}
}

func TestCPGuardRefusesBothMethodsWithoutAnE1Profile(t *testing.T) {
	f := newCPFixture(t)
	f.e1 = false
	for _, m := range []string{"file.put", "file.get"} {
		_, err := f.guard.Admit(f.call(m, "a.txt"))
		r := wantCPRefusal(t, err, "A8")
		if !strings.Contains(r.Detail, "E1") {
			t.Errorf("detail %q does not name the E1 profile", r.Detail)
		}
	}
	f.e1 = true
	if _, err := f.guard.Admit(f.call("file.put", "a.txt")); err != nil {
		t.Errorf("with an E1 profile the call was refused: %v", err)
	}
}

func TestCPGuardWorkspaceAndCallerMustBeNamed(t *testing.T) {
	f := newCPFixture(t)
	ok := f.call("file.put", "a.txt")
	for name, mod := range map[string]func(*cpCall){
		"a workspace the policy does not name":  func(c *cpCall) { c.Workspace = "other" },
		"an empty workspace":                    func(c *cpCall) { c.Workspace = "" },
		"a key the policy does not name":        func(c *cpCall) { c.Caller.fingerprint = "SHA256:stranger" },
		"local, which the policy does not name": func(c *cpCall) { c.Caller = caller{scope: ScopeAdmin, local: true} },
		"a method that is neither put nor get":  func(c *cpCall) { c.Method = "file.list" },
		"a fingerprint that is only a prefix":   func(c *cpCall) { c.Caller.fingerprint = cpTestFP[:8] },
	} {
		c := ok
		mod(&c)
		_, err := f.guard.Admit(c)
		if err == nil {
			t.Errorf("%s: the call passed", name)
			continue
		}
		wantCPRefusal(t, err, "A3")
	}
}

func TestCPGuardLocalIsACallerThePolicyMustName(t *testing.T) {
	f := newCPFixture(t)
	f.writePolicy(strings.Replace(f.policyDoc(), "\n[[workspaces.ws.callers]]", "\n[[workspaces.ws.callers]]\nid = \"local\"\ndirections = [\"get\"]\n\n[[workspaces.ws.callers]]", 1))
	local := f.call("file.get", "a.txt")
	local.Caller = caller{scope: ScopeAdmin, local: true}
	if _, err := f.guard.Admit(local); err != nil {
		t.Fatalf("local named for get: %v", err)
	}
	local.Method = "file.put"
	_, err := f.guard.Admit(local)
	wantCPRefusal(t, err, "A3")
	// A remote key cannot claim to be local by spelling the word as its
	// fingerprint.
	remote := f.call("file.get", "a.txt")
	remote.Caller.fingerprint = "local"
	_, err = f.guard.Admit(remote)
	wantCPRefusal(t, err, "A3")
}

func TestCPGuardDirectionsNarrowByWorkspaceAndCaller(t *testing.T) {
	f := newCPFixture(t)
	f.writePolicy(strings.Replace(f.policyDoc(), `directions = ["put", "get"]`+"\n\n[[", `directions = ["get"]`+"\n\n[[", 1))
	_, err := f.guard.Admit(f.call("file.put", "a.txt"))
	wantCPRefusal(t, err, "A3")
	if _, err := f.guard.Admit(f.call("file.get", "a.txt")); err != nil {
		t.Errorf("get was refused: %v", err)
	}
	// The workspace allows both; the caller's row allows only put.
	f.writePolicy(strings.Replace(f.policyDoc(), "id = \""+cpTestFP+"\"\ndirections = [\"put\", \"get\"]", "id = \""+cpTestFP+"\"\ndirections = [\"put\"]", 1))
	_, err = f.guard.Admit(f.call("file.get", "a.txt"))
	wantCPRefusal(t, err, "A3")
	if _, err := f.guard.Admit(f.call("file.put", "a.txt")); err != nil {
		t.Errorf("put was refused: %v", err)
	}
	// Neither direction: the workspace is named and turned off.
	f.writePolicy(strings.Replace(f.policyDoc(), `directions = ["put", "get"]`+"\n\n[[", `directions = []`+"\n\n[[", 1))
	for _, m := range []string{"file.put", "file.get"} {
		_, err := f.guard.Admit(f.call(m, "a.txt"))
		wantCPRefusal(t, err, "A3")
	}
}

func TestCPGuardPrefixesNarrowPerCallerAndDirection(t *testing.T) {
	f := newCPFixture(t)
	f.writePolicy(f.policyDoc() + "put_prefixes = [\"in\", \"drop/box\"]\nget_prefixes = [\"out\"]\n")
	for _, tc := range []struct {
		m, p string
		ok   bool
	}{
		{"file.put", "in/a.txt", true},
		{"file.put", "in", true},
		{"file.put", "drop/box/x/y.txt", true},
		{"file.put", "out/a.txt", false},
		{"file.put", "input/a.txt", false},
		{"file.put", "drop/a.txt", false},
		{"file.get", "out/a.txt", true},
		{"file.get", "in/a.txt", false},
	} {
		_, err := f.guard.Admit(f.call(tc.m, tc.p))
		switch {
		case tc.ok && err != nil:
			t.Errorf("%s %s refused: %v", tc.m, tc.p, err)
		case !tc.ok && err == nil:
			t.Errorf("%s %s passed, want a refusal", tc.m, tc.p)
		case !tc.ok:
			wantCPRefusal(t, err, "A3")
		}
	}
}

// A4: a credential-push key may never call either method, and until the file
// scope exists (P6) only admin keys and the local socket reach the guard.
func TestCPGuardCredentialPushKeyIsRefused(t *testing.T) {
	f := newCPFixture(t)
	for _, m := range []string{"file.put", "file.get"} {
		c := f.call(m, "a.txt")
		c.Caller.scope = ScopeCredentialPush
		_, err := f.guard.Admit(c)
		wantCPRefusal(t, err, "A4")
	}
}

func TestCPGuardRunsTheStringRulesAndK1(t *testing.T) {
	f := newCPFixture(t)
	for path, rule := range map[string]string{
		"../x": "C2", "/etc/x": "C1", ".marvel-cp-tmp/x": "C11",
		"secrets/credentials/x": "K1", ".ssh/id_ed25519": "K1",
	} {
		for _, m := range []string{"file.put", "file.get"} {
			_, err := f.guard.Admit(f.call(m, path))
			wantCPRefusal(t, err, rule)
		}
	}
}

// U1, U4: every call writes its line, and a refusal's rule is on the wire and
// in the file alike.
func TestCPGuardEveryRefusalWritesItsLine(t *testing.T) {
	f := newCPFixture(t)
	type step struct {
		name string
		do   func() cpCall
		rule string
	}
	steps := []step{
		{"unknown workspace", func() cpCall { c := f.call("file.put", "a.txt"); c.Workspace = "other"; return c }, "A3"},
		{"credential push", func() cpCall { c := f.call("file.get", "a.txt"); c.Caller.scope = ScopeCredentialPush; return c }, "A4"},
		{"string rule", func() cpCall { return f.call("file.put", "a//b") }, "C2"},
		{"K1", func() cpCall { return f.call("file.get", "x/auth.json") }, "K1"},
		{"bound", func() cpCall { f.bound = 0; return f.call("file.put", "a.txt") }, "I5"},
		{"policy off", func() cpCall { f.bound = 1; f.writePolicy("enabled = false\n"); return f.call("file.get", "a.txt") }, "A2"},
	}
	for i, st := range steps {
		c := st.do()
		_, err := f.guard.Admit(c)
		r := wantCPRefusal(t, err, st.rule)
		lines := f.auditLines()
		if len(lines) != i+1 {
			t.Fatalf("%s: %d audit lines after %d refusals", st.name, len(lines), i+1)
		}
		l := lines[i]
		if l["outcome"] != "refused" || l["rule"] != r.Rule || l["detail"] != r.Detail {
			t.Errorf("%s: line %v does not match the refusal %q", st.name, l, r.Error())
		}
		if l["direction"] != strings.TrimPrefix(c.Method, "file.") || l["workspace"] != c.Workspace || l["path"] != c.Path {
			t.Errorf("%s: line %v lacks the call's direction, workspace or path", st.name, l)
		}
		if l["scope"] != string(c.Caller.scope) || l["caller"] != cpTestFP {
			t.Errorf("%s: line %v lacks the caller or its scope", st.name, l)
		}
		if _, has := l["sha256"]; has {
			t.Errorf("%s: a refusal's line carries a digest %v", st.name, l["sha256"])
		}
		if want := "refused: " + r.Rule + " (" + r.Detail + ")"; err.Error() != want {
			t.Errorf("%s: wire text %q, want %q", st.name, err.Error(), want)
		}
	}
}

func TestCPGuardLocalCallerIsRecordedAsLocal(t *testing.T) {
	f := newCPFixture(t)
	c := f.call("file.put", "a.txt")
	c.Caller = caller{scope: ScopeAdmin, local: true}
	_, _ = f.guard.Admit(c)
	lines := f.auditLines()
	if len(lines) != 1 || lines[0]["caller"] != "local" {
		t.Errorf("lines %v, want one with caller local", lines)
	}
}

// A K1 refusal records the name and the rule and no digest, since a digest of a
// refused credential file is a fingerprint of a secret.
func TestCPGuardK1LineCarriesNoDigest(t *testing.T) {
	f := newCPFixture(t)
	c := f.call("file.put", "keys/id_ed25519")
	_, err := f.guard.Admit(c)
	wantCPRefusal(t, err, "K1")
	l := f.auditLines()[0]
	if l["path"] != "keys/id_ed25519" || l["rule"] != "K1" {
		t.Errorf("line %v lacks the name or the rule", l)
	}
	raw, _ := os.ReadFile(f.auditPath)
	if strings.Contains(string(raw), "sha256") || strings.Contains(string(raw), "old_sha256") {
		t.Errorf("a K1 line mentions a digest: %s", raw)
	}
}

func TestCPGuardEventCarriesNoPathText(t *testing.T) {
	f := newCPFixture(t)
	const path = "zz-marker-dir/zz-marker.txt"
	// Two refused calls. An admitted call emits nothing here: the outcome of a
	// placement or a read is the event (P4, P5).
	_, err := f.guard.Admit(f.call("file.put", path+"/auth.json"))
	wantCPRefusal(t, err, "K1")
	_, err = f.guard.Admit(f.call("file.put", "zz-marker//x"))
	wantCPRefusal(t, err, "C2")
	if _, err := f.guard.Admit(f.call("file.put", "a.txt")); err != nil {
		t.Fatalf("admit: %v", err)
	}
	evs := f.events.all()
	if len(evs) != 2 {
		t.Fatalf("%d events for two refusals and an admission, want 2", len(evs))
	}
	for _, ev := range evs {
		b, _ := json.Marshal(ev)
		noPathText(t, "event", string(b), "zz-marker", f.root, f.jail)
		if string(ev.Kind) != "file.put" {
			t.Errorf("kind %q, want file.put", ev.Kind)
		}
	}
	sum := sha256.Sum256([]byte(path + "/auth.json"))
	if b, _ := json.Marshal(evs[0]); !strings.Contains(string(b), hex.EncodeToString(sum[:])) {
		t.Errorf("event %s lacks the path digest", b)
	}
}

// The audit fails closed: a call whose line cannot be written is refused before
// anything enters the jail.
func TestCPGuardWithoutAnAuditFileRefusesAndTouchesNothing(t *testing.T) {
	f := newCPFixture(t)
	f.audit = nil
	f.rebuild()
	before := dirNames(t, f.jail)
	for _, m := range []string{"file.put", "file.get"} {
		_, err := f.guard.Admit(f.call(m, "a.txt"))
		r := wantCPRefusal(t, err, "U1")
		noPathText(t, "refusal", r.Error(), f.root, f.logDir)
	}
	if after := dirNames(t, f.jail); strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("the jail changed: %v then %v", before, after)
	}
	if len(f.logLines()) == 0 {
		t.Error("the daemon log says nothing about the lost audit")
	}
}

func TestCPGuardRefusesWhenTheAuditWriterHasClosed(t *testing.T) {
	f := newCPFixture(t)
	if err := f.audit.Close(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []cpCall{f.call("file.put", "a.txt"), f.call("file.put", "../x")} {
		_, err := f.guard.Admit(c)
		wantCPRefusal(t, err, "U1")
	}
}

// A6: one daemon-log line when a call's policy result differs from the last
// call's, naming the rule and never the policy's contents. The first call after
// a start always writes one.
func TestCPGuardLogsOnlyChangesOfThePolicyResult(t *testing.T) {
	f := newCPFixture(t)
	call := f.call("file.put", "a.txt")
	steps := []struct {
		doc   string
		lines int
	}{
		{f.policyDoc(), 1},
		{f.policyDoc(), 1},
		{"enabled = false\n# zz-marker-secret\n", 2},
		{"enabled = false\n# zz-marker-secret\n", 2},
		{f.policyDoc(), 3},
		{"enabled = true\nzz-marker-key = 1\n", 4},
		{"enabled = true\nzz-marker-key = 1\n", 4},
	}
	for i, st := range steps {
		f.writePolicy(st.doc)
		_, _ = f.guard.Admit(call)
		if got := len(f.logLines()); got != st.lines {
			t.Fatalf("step %d: %d log lines %q, want %d", i, got, f.logLines(), st.lines)
		}
	}
	lines := f.logLines()
	if !strings.Contains(lines[0], "ok") || !strings.Contains(lines[1], "A2") || !strings.Contains(lines[3], "A1") {
		t.Errorf("log lines %q do not name the result and its rule", lines)
	}
	for _, l := range lines {
		noPathText(t, "log line", l, "zz-marker", f.root)
	}
}

func TestCPGuardFirstCallAfterAStartLogsEvenIfNothingChanged(t *testing.T) {
	f := newCPFixture(t)
	_, _ = f.guard.Admit(f.call("file.put", "a.txt"))
	f.rebuild() // a daemon start: the previous result lives in memory only
	before := len(f.logLines())
	_, _ = f.guard.Admit(f.call("file.put", "a.txt"))
	if got := len(f.logLines()); got != before+1 {
		t.Errorf("%d log lines after a restart, want one more than %d", got, before)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, filepath.Join(dir, e.Name()))
	}
	return out
}

// A workspace the policy names but gives no jail has no jail: both methods
// refuse it (A3).
func TestCPGuardWorkspaceWithoutAJailIsRefused(t *testing.T) {
	f := newCPFixture(t)
	f.writePolicy(strings.Replace(f.policyDoc(), "jail = "+`"`+f.jail+`"`+"\n", "", 1))
	for _, m := range []string{"file.put", "file.get"} {
		_, err := f.guard.Admit(f.call(m, "a.txt"))
		r := wantCPRefusal(t, err, "A3")
		if !strings.Contains(r.Detail, "jail") {
			t.Errorf("detail %q does not name the missing jail", r.Detail)
		}
	}
}

// A refusal's detail can name a policy key, since A1 names the key to the
// caller. The event leaves the host, so it carries the rule and not the detail.
func TestCPGuardEventLeavesOutAPolicyKeyName(t *testing.T) {
	f := newCPFixture(t)
	f.writePolicy(f.policyDoc() + "\nzz-marker-key = 1\n")
	_, err := f.guard.Admit(f.call("file.put", "a.txt"))
	r := wantCPRefusal(t, err, "A1")
	if !strings.Contains(r.Detail, "zz-marker-key") {
		t.Fatalf("detail %q does not name the unknown key", r.Detail)
	}
	evs := f.events.all()
	if len(evs) != 1 {
		t.Fatalf("%d events, want 1", len(evs))
	}
	b, _ := json.Marshal(evs[0])
	noPathText(t, "event", string(b), "zz-marker")
	if !strings.Contains(string(b), "A1") {
		t.Errorf("event %s lacks the rule", b)
	}
}
