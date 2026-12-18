package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// svcSession is a session on a harness with the backend fields, credential
// source, account home and declared login label the SERVICE cell reads.
func svcSession(name string, intended, resolved api.Backend, src api.BackendCredentialSource, home, label string) api.Session {
	s := api.Session{Name: name, Workspace: "ws", Team: "squad", Role: "worker", State: api.SessionRunning, PaneID: "%3"}
	s.Runtime.Name = "claude"
	s.BackendIntended = intended
	s.BackendResolved = resolved
	s.BackendCredentialSource = src
	s.AccountHome = home
	s.Runtime.AccountLabel = label
	// A current record with no account home is one where marvel looked for a
	// home at spawn and found none.
	if home == "" {
		s.HomeSource = api.HomeNone
	}
	return s
}

// svcCells renders name and the five columns the service set expands to, and
// returns the cells after the name joined by one space, as the composite SERVICE
// cell printed them. A login that is the dash is left off, as the composite cell
// left an absent label off.
func svcCells(t *testing.T, sessions ...api.Session) map[string]string {
	t.Helper()
	table := renderSessionTableCols(sessions, columnsOrFatal(t, "name,runtime,backend,cred,home,login", nil))
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimRight(table, "\n"), "\n")[1:] {
		cells := splitColumns(line)
		if n := len(cells); n > 0 && cells[n-1] == "-" && n == 6 {
			cells = cells[:n-1]
		}
		out[cells[0]] = strings.Join(cells[1:], " ")
	}
	return out
}

// The service set's columns are registered, opt-in and outside the wide set:
// they show only when asked for (svccol-1). The composite SERVICE cell is gone;
// service and acct stay as named sets.
func TestServiceColumnIsOptInNotWide(t *testing.T) {
	for _, name := range []string{"backend", "cred", "authhome", "login"} {
		if _, ok := lookupSessionColumn(name); !ok {
			t.Errorf("%s is not a registered column", name)
		}
		if !optInColumns[name] {
			t.Errorf("%s is not opt-in, so the default table would gain a column", name)
		}
		if slices.Contains(wideSessionColumns, name) {
			t.Errorf("%s is in the wide set", name)
		}
		if slices.Contains(fitPriority, name) {
			t.Errorf("%s is in fitPriority, so it would not be cut first from rest", name)
		}
	}
	if _, ok := lookupSessionColumn("service"); ok {
		t.Error("service is still a registered column; it is a named set")
	}
}

// The backend field prints the raw resolved backend, with the intent only
// where it differs (S3).
func TestServiceBackendCell(t *testing.T) {
	for _, tc := range []struct {
		name               string
		intended, resolved api.Backend
		want               string
	}{
		{"resolved empty prints a dash", "", "", "claude - ambient default-home"},
		{"intent empty prints resolved", "", api.BackendBedrock, "claude bedrock ambient default-home"},
		{"subscription on default prints subscription", api.BackendSubscription, api.BackendDefaultName, "claude subscription ambient default-home"},
		{"subscription resolved to bedrock is flagged", api.BackendSubscription, api.BackendBedrock, "claude bedrock!subscription ambient default-home"},
		{"bedrock on bedrock prints bedrock", api.BackendBedrock, api.BackendBedrock, "claude bedrock ambient default-home"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := svcCells(t, svcSession("a", tc.intended, tc.resolved, api.BackendCredentialAmbient, "", ""))["a"]
			if got != tc.want {
				t.Errorf("cell = %q, want %q", got, tc.want)
			}
		})
	}
}

// A session marvel never classified prints dashes, not the default backend
// that AccountKeyOf would assume.
func TestServiceNeverClassifiedPrintsDashes(t *testing.T) {
	got := svcCells(t, svcSession("a", "", "", "", "", ""))["a"]
	if got != "claude - - default-home" {
		t.Errorf("cell = %q, want %q", got, "claude - - default-home")
	}
}

// The home field is the last element of the cleaned home.
func TestServiceHomeIsLastElement(t *testing.T) {
	got := svcCells(t, svcSession("a", "", api.BackendDefaultName, api.BackendCredentialAmbient, "/Users/x/.claude-acct/alt-ultra/", ""))["a"]
	if got != "claude default ambient alt-ultra" {
		t.Errorf("cell = %q, want the home shown as its last element alt-ultra", got)
	}
}

// Two distinct homes that share a last element print in full; rows on one home
// do not collide with themselves (X4).
func TestServiceHomeCollisionCountsDistinctHomes(t *testing.T) {
	mk := func(name, home string) api.Session {
		return svcSession(name, "", api.BackendDefaultName, api.BackendCredentialAmbient, home, "")
	}
	got := svcCells(t, mk("a", "/a/x"), mk("b", "/b/x"), mk("c", "/b/y"))
	if want := "claude default ambient /a/x"; got["a"] != want {
		t.Errorf("a = %q, want %q", got["a"], want)
	}
	if want := "claude default ambient /b/x"; got["b"] != want {
		t.Errorf("b = %q, want %q", got["b"], want)
	}
	if want := "claude default ambient y"; got["c"] != want {
		t.Errorf("c = %q, want %q (its last element is not shared)", got["c"], want)
	}
	same := svcCells(t, mk("a", "/a/x"), mk("b", "/a/x"))
	for _, n := range []string{"a", "b"} {
		if want := "claude default ambient x"; same[n] != want {
			t.Errorf("%s = %q, want %q (one home is not a collision)", n, same[n], want)
		}
	}
}

// The collision count is per cluster, over every row of the reply (X4).
func TestServiceCollisionIsPerCluster(t *testing.T) {
	mk := func(name, cluster, home string) api.Session {
		s := svcSession(name, "", api.BackendDefaultName, api.BackendCredentialAmbient, home, "")
		s.Cluster = cluster
		return s
	}
	got := svcCells(t, mk("a", "k", "/a/x"), mk("b", "m", "/b/x"))
	for _, n := range []string{"a", "b"} {
		if want := "claude default ambient x"; got[n] != want {
			t.Errorf("%s = %q, want %q (the same last element on two clusters is not a collision)", n, got[n], want)
		}
	}
	both := svcCells(t, mk("a", "k", "/a/x"), mk("b", "k", "/b/x"))
	if want := "claude default ambient /a/x"; both["a"] != want {
		t.Errorf("a = %q, want %q (a collision inside one cluster)", both["a"], want)
	}
}

// A home whose last element is literally default-home always prints in full,
// so it cannot read as the empty home.
func TestServiceLiteralDefaultHomeAlwaysFullPath(t *testing.T) {
	got := svcCells(t, svcSession("a", "", api.BackendDefaultName, api.BackendCredentialAmbient, "/p/default-home", ""))["a"]
	if want := "claude default ambient /p/default-home"; got != want {
		t.Errorf("cell = %q, want %q", got, want)
	}
}

// The label prints as declared after the home; absent, nothing follows, with
// no trailing space (svccol-2).
func TestServiceLabelPrintsAsWrittenAbsentPrintsNothing(t *testing.T) {
	with := svcSession("a", api.BackendSubscription, api.BackendDefaultName, api.BackendCredentialAmbient, "/h/alt-ultra", "ultra")
	without := svcSession("b", api.BackendSubscription, api.BackendDefaultName, api.BackendCredentialAmbient, "/h/alt-ultra", "")
	homes := countServiceHomes([]api.Session{with, without})
	if got, want := newSessionRow(with, homes).login, "ultra"; got != want {
		t.Errorf("labelled LOGIN = %q, want %q", got, want)
	}
	if got, want := newSessionRow(without, homes).login, "-"; got != want {
		t.Errorf("unlabelled LOGIN = %q, want %q, a dash for an absent field", got, want)
	}
}

// A label is declared text and goes through the same draw filter as every cell:
// an escape in it is replaced, and the tally counts the field.
func TestServiceLabelWithEscIsDrawnAsPlaceholder(t *testing.T) {
	s := svcSession("a", "", api.BackendDefaultName, api.BackendCredentialAmbient, "/h/x", "ul\x1b[31mtra")
	cols := drawableColumns(columnsOrFatal(t, "name,home,login", nil))
	table := renderSessionTableCols([]api.Session{s}, cols)
	if strings.ContainsRune(table, 0x1b) {
		t.Errorf("the table carries an escape byte: %q", table)
	}
	var tally undrawTally
	tally.cells([]api.Session{s}, columnsOrFatal(t, "name,home,login", nil))
	if tally.fields != 1 {
		t.Errorf("tally counted %d fields, want 1 (the label)", tally.fields)
	}
}

// The table, the legend scan and the undrawable tally all build rows from the
// same home count (S8), so a collision reads the same in each.
func TestServiceCellSameAcrossHoldLastActiveAndTable(t *testing.T) {
	a := svcSession("a", "", api.BackendDefaultName, api.BackendCredentialAmbient, "/a/x", "")
	b := svcSession("b", "", api.BackendDefaultName, api.BackendCredentialAmbient, "/b/x", "")
	sessions := []api.Session{a, b}
	table := cellsOf(t, "home", sessions...)
	rows := map[string]string{
		"a": newSessionRow(a, countServiceHomes(sessions)).home,
		"b": newSessionRow(b, countServiceHomes(sessions)).home,
	}
	for n, want := range rows {
		if len(table[n]) != 1 || table[n][0] != want {
			t.Errorf("%s: table cell %q differs from the row cell %q", n, table[n], want)
		}
	}
	if len(table["a"]) != 1 || !strings.Contains(table["a"][0], "/a/x") {
		t.Errorf("a = %q, want the full path (a collision with b)", table["a"])
	}
	// The tally's cells and the legend scan take the whole reply, not a row.
	var tally undrawTally
	tally.cells(sessions, columnsOrFatal(t, "name,home,login", nil))
	if tally.fields != 0 {
		t.Errorf("tally counted %d fields on clean cells", tally.fields)
	}
	if sourceMarkOnScreen(sessions, columnsOrFatal(t, "name,home,login", nil)) {
		t.Error("the legend scan found a source mark in HOME or LOGIN")
	}
}

// The source field names the bearer kinds the tmux environment held at spawn
// (svccol-3). A record from before the field reads as plain ambient (V2).
func TestServiceAmbientCells(t *testing.T) {
	for _, tc := range []struct {
		bearer string
		want   string
	}{
		{"none", "claude default ambient default-home"},
		{"api-key+oauth-token", "claude default ambient:api-key+oauth-token default-home"},
		{"auth-token", "claude default ambient:auth-token default-home"},
		{"unknown", "claude default ambient:? default-home"},
		{"", "claude default ambient default-home"},
	} {
		s := svcSession("a", "", api.BackendDefaultName, api.BackendCredentialAmbient, "", "")
		s.AmbientBearer = tc.bearer
		if got := svcCells(t, s)["a"]; got != tc.want {
			t.Errorf("bearer %q: cell = %q, want %q", tc.bearer, got, tc.want)
		}
	}
	other := svcSession("b", "", api.BackendDefaultName, api.BackendCredentialAWSProfile, "", "")
	other.AmbientBearer = "api-key"
	if got, want := svcCells(t, other)["b"], "claude default aws-profile default-home"; got != want {
		t.Errorf("a non-ambient source: cell = %q, want %q", got, want)
	}
}

// A stored value outside the closed set (a reply from another daemon version)
// prints as unknown, and its text never reaches the screen.
func TestServiceOutOfSetBearerPrintsUnknown(t *testing.T) {
	s := svcSession("a", "", api.BackendDefaultName, api.BackendCredentialAmbient, "", "")
	s.AmbientBearer = "api-key+SENTINEL"
	got := svcCells(t, s)["a"]
	if got != "claude default ambient:? default-home" || strings.Contains(got, "SENTINEL") {
		t.Errorf("cell = %q, want ambient:? and no stored text", got)
	}
}

// The help paragraph for SERVICE says the label is declared and that every cell
// is diagnostic only: nothing gates or acts on it (design section 5).
func TestGetHelpSaysServiceIsDiagnosticOnly(t *testing.T) {
	long := getCmd().Long
	_, para, ok := strings.Cut(long, "SERVICE (opt-in")
	if !ok {
		t.Fatal("the get help has no SERVICE paragraph")
	}
	if i := strings.Index(para, "\n\n"); i >= 0 {
		para = para[:i]
	}
	for _, want := range []string{"The label is declared", "diagnostic only"} {
		if !strings.Contains(para, want) {
			t.Errorf("the SERVICE paragraph lacks %q:\n%s", want, para)
		}
	}
}

// Plain ambient has two readings under V2, and the help says both: none were
// seen, or the session was spawned before the record existed and nothing was
// looked at.
func TestGetHelpPlainAmbientNamesBothReadings(t *testing.T) {
	_, para, ok := strings.Cut(getCmd().Long, "SERVICE (opt-in")
	if !ok {
		t.Fatal("the get help has no SERVICE paragraph")
	}
	if i := strings.Index(para, "\n\n"); i >= 0 {
		para = para[:i]
	}
	// The help wraps lines by hand, so compare with the whitespace collapsed.
	para = strings.Join(strings.Fields(para), " ")
	if !strings.Contains(para, "before it was recorded") {
		t.Errorf("the SERVICE paragraph does not say plain ambient also covers a session spawned before the record:\n%s", para)
	}
}

// ACCT folds the cluster in on any cluster-set read, including --all-clusters
// with one configured cluster, so the help says "cluster-set read" and not
// "several clusters".
func TestGetHelpAcctFoldNamesAClusterSetRead(t *testing.T) {
	long := getCmd().Long
	if !strings.Contains(long, "cluster-set read") {
		t.Error("the get help does not name the cluster-set read for the ACCT fold")
	}
	if strings.Contains(long, "read of several clusters") {
		t.Error("the get help still says \"read of several clusters\"; one configured cluster under --all-clusters also folds")
	}
}

// An inherited ANTHROPIC_PROFILE name prints as its own kind.
func TestServiceSourcePrintsAmbientProfile(t *testing.T) {
	s := svcSession("a", "", api.BackendDefaultName, api.BackendCredentialAmbient, "", "")
	s.AmbientBearer = "profile"
	if got, want := svcCells(t, s)["a"], "claude default ambient:profile default-home"; got != want {
		t.Errorf("cell = %q, want %q", got, want)
	}
}

// homedSession is an ambient claude session whose spawn record says where its
// home came from. A role source also carries the variable in the role env.
func homedSession(name string, source api.HomeSource, path string) api.Session {
	s := svcSession(name, "", api.BackendDefaultName, api.BackendCredentialAmbient, "", "")
	s.HomeSource, s.HomePath = source, path
	if source == api.HomeFromRole {
		s.Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": path}
	}
	return s
}

func cellOf(t *testing.T, column string, s api.Session) string {
	t.Helper()
	cells := cellsOf(t, column, s)[s.Name]
	return strings.Join(cells, "  ")
}

// A seat whose role or declared account names a login home, and no helper,
// prints login-dir once marvel looked and saw no inherited name. A record from
// before the home record goes by the role env. Where the names were never
// checked, marvel does not know that nothing outranks the home.
func TestServiceSourceLoginDirForDeclaredHome(t *testing.T) {
	legacy := homedSession("a", api.HomeFromRole, "/h/alt")
	legacy.HomeSource, legacy.HomePath = "", ""
	for name, s := range map[string]api.Session{
		"role":    homedSession("a", api.HomeFromRole, "/h/alt"),
		"account": homedSession("a", api.HomeFromAccount, "/h/b"),
		"legacy":  legacy,
	} {
		s.AmbientBearer = api.AmbientBearerNone
		if got := cellOf(t, "cred", s); got != "login-dir" {
			t.Errorf("%s: CRED = %q, want login-dir", name, got)
		}
		s.AmbientBearer = ""
		if got := cellOf(t, "cred", s); got != "login-dir:?" {
			t.Errorf("%s, never checked: CRED = %q, want login-dir:?", name, got)
		}
	}
}

// An inherited bearer or named profile outranks a declared home, and the cell
// marks it. A bearer tmux could not report is not claimed as a shadow.
func TestServiceSourceShadowedLoginDir(t *testing.T) {
	for bearer, want := range map[string]string{
		"api-key":         "ambient:api-key!login-dir",
		"profile":         "ambient:profile!login-dir",
		"api-key+profile": "ambient:api-key+profile!login-dir",
		"unknown":         "login-dir:?",
		"SENTINEL":        "login-dir:?",
	} {
		s := homedSession("a", api.HomeFromRole, "/h/alt")
		s.AmbientBearer = bearer
		if got := cellOf(t, "cred", s); got != want {
			t.Errorf("bearer %q: CRED = %q, want %q", bearer, got, want)
		}
	}
}

// Where nothing declared a home the cell is as before, and so is a declared
// source other than ambient. This pins behavior and passes without the change.
func TestServiceSourceAmbientWithoutHomeUnchanged(t *testing.T) {
	for _, source := range []api.HomeSource{api.HomeFromTmux, api.HomeNone, api.HomeUnknown, ""} {
		s := homedSession("a", source, "")
		if source == api.HomeFromTmux {
			s.HomePath = "/h/alt"
		}
		if got := cellOf(t, "cred", s); got != "ambient" {
			t.Errorf("source %q: CRED = %q, want ambient", source, got)
		}
		s.AmbientBearer = "api-key"
		if got := cellOf(t, "cred", s); got != "ambient:api-key" {
			t.Errorf("source %q: CRED = %q, want ambient:api-key", source, got)
		}
	}
	helper := homedSession("a", api.HomeFromRole, "/h/alt")
	helper.BackendCredentialSource = api.BackendCredentialAWSProfile
	if got := cellOf(t, "cred", helper); got != "aws-profile" {
		t.Errorf("helper: CRED = %q, want aws-profile", got)
	}
	goose := svcSession("a", "", api.BackendDefaultName, api.BackendCredentialAmbient, "/h/g", "")
	goose.Runtime.Name = "goose"
	if got := cellOf(t, "cred", goose); got != "ambient" {
		t.Errorf("goose: CRED = %q, want ambient", got)
	}
}

// marvel has no classifier for how a codex seat obtains its credential, so it
// prints ? where it would print ambient. A declared source still prints.
func TestServiceSourceCodexPrintsUnknown(t *testing.T) {
	s := svcSession("a", "", api.BackendDefaultName, api.BackendCredentialAmbient, "/h/c", "")
	s.Runtime.Name = "codex"
	for _, bearer := range []string{"", "none", "api-key", "unknown"} {
		s.AmbientBearer = bearer
		if got := cellOf(t, "cred", s); got != "?" {
			t.Errorf("bearer %q: CRED = %q, want ?", bearer, got)
		}
	}
	s.BackendCredentialSource = api.BackendCredentialAWSProfile
	if got := cellOf(t, "cred", s); got != "aws-profile" {
		t.Errorf("declared source: CRED = %q, want aws-profile", got)
	}
}

// Where marvel could not see a claude seat's home it prints ?, never a guessed
// default-home.
func TestAuthhomeUnknownProvenancePrintsQuestion(t *testing.T) {
	legacyRole := homedSession("a", api.HomeFromRole, "/h/alt")
	legacyRole.HomeSource, legacyRole.HomePath = "", ""
	codex := svcSession("a", "", api.BackendDefaultName, api.BackendCredentialAmbient, "", "")
	codex.Runtime.Name, codex.HomeSource = "codex", ""
	for name, tc := range map[string]struct {
		s    api.Session
		want string
	}{
		"unknown":            {homedSession("a", api.HomeUnknown, ""), "?"},
		"before the record":  {homedSession("a", "", ""), "?"},
		"outside the set":    {homedSession("a", "elsewhere", "/h/x"), "?"},
		"looked, found none": {homedSession("a", api.HomeNone, ""), "default-home"},
		"legacy role home":   {legacyRole, "alt"},
		"codex":              {codex, "default-home"},
	} {
		if got := cellOf(t, "home", tc.s); got != tc.want {
			t.Errorf("%s: AUTHHOME = %q, want %q", name, got, tc.want)
		}
	}
}

// A home that came from the tmux environment is marked, since no manifest
// names it.
func TestAuthhomeFromTmuxIsMarked(t *testing.T) {
	if got := cellOf(t, "home", homedSession("a", api.HomeFromTmux, "/h/alt")); got != "alt (tmux)" {
		t.Errorf("AUTHHOME = %q, want %q", got, "alt (tmux)")
	}
	a := homedSession("a", api.HomeFromTmux, "/a/x")
	b := homedSession("b", api.HomeFromRole, "/b/x")
	got := cellsOf(t, "home", a, b)
	for name, want := range map[string]string{"a": "/a/x (tmux)", "b": "/b/x"} {
		if strings.Join(got[name], "  ") != want {
			t.Errorf("%s: AUTHHOME = %q, want %q", name, got[name], want)
		}
	}
}

// A declared account's override wins over the role's home at launch, so the
// cell shows the home the record holds and not the role's.
func TestAuthhomeAccountHomeFromRecord(t *testing.T) {
	s := homedSession("a", api.HomeFromAccount, "/h/account-b")
	s.Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/h/role-a"}
	if got := cellOf(t, "home", s); got != "account-b" {
		t.Errorf("AUTHHOME = %q, want account-b", got)
	}
}

// A home path read from tmux can hold any byte. The drawn table carries none
// of its control characters.
func TestAuthhomeControlCharactersAreNotDrawn(t *testing.T) {
	s := homedSession("a", api.HomeFromTmux, "/h/a\x1b[31mb\nc")
	table := renderSessionTableCols([]api.Session{s}, drawableColumns(columnsOrFatal(t, "name,home", nil)))
	if strings.ContainsRune(table, 0x1b) || strings.Count(table, "\n") != 2 {
		t.Errorf("the table carries a control character from the path: %q", table)
	}
	if want := "a\uFFFD[31mb\uFFFDc (tmux)"; !strings.Contains(table, want) {
		t.Errorf("table = %q, want it to hold %q", table, want)
	}
}

// The help says what login-dir claims, and what it does not.
func TestGetHelpNamesLoginDir(t *testing.T) {
	long := strings.Join(strings.Fields(getCmd().Long), " ")
	for _, want := range []string{"login-dir means", "login-dir:?"} {
		if !strings.Contains(long, want) {
			t.Errorf("the get help lacks %q", want)
		}
	}
}

// login-dir is what the role or account says, so the help calls it that, says
// what marvel does not look at, says what the codex home cell is, and cites the
// harness doc it leans on with the day it was read.
func TestGetHelpSaysLoginDirIsDeclared(t *testing.T) {
	long := strings.Join(strings.Fields(getCmd().Long), " ")
	for _, want := range []string{
		"login-dir is a declaration",
		"marvel does not open that directory, and marvel get does not ask the harness who is signed in",
		"For a codex seat AUTHHOME is the home its auth.json is linked from",
		"code.claude.com/docs/en/authentication, read 2026-12-17",
	} {
		if !strings.Contains(long, want) {
			t.Errorf("the get help lacks %q", want)
		}
	}
}

// And it names what can outrank the stored login without marvel seeing it, as a
// reading that was not tested, and the sign-in a directory does not separate.
func TestGetHelpNamesWhatOutranksLoginDir(t *testing.T) {
	long := strings.Join(strings.Fields(getCmd().Long), " ")
	for _, want := range []string{
		"not tested",
		"apiKeyHelper",
		"a settings file can set CLAUDE_CODE_OAUTH_TOKEN",
		"marvel's reading, not on the cited page",
		"cloud provider",
		"launch wrapper",
		"gateway sign-in",
		"Console sign-ins made without an API key",
	} {
		if !strings.Contains(long, want) {
			t.Errorf("the get help lacks %q", want)
		}
	}
}

// The forms a cell can print that the word lists do not explain.
func TestGetHelpExplainsTheOtherServiceForms(t *testing.T) {
	long := strings.Join(strings.Fields(getCmd().Long), " ")
	for _, want := range []string{
		"CRED reads ? for a codex seat on an ambient source",
		"AUTHHOME reads <name> (tmux)",
		"AUTHHOME reads ? where marvel cannot tell",
	} {
		if !strings.Contains(long, want) {
			t.Errorf("the get help lacks %q", want)
		}
	}
}
