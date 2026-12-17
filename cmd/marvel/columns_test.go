package main

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
)

func headersOf(cols []sessionColumn) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = c.header
	}
	return out
}

var todaysHeaders = []string{
	"WORKSPACE", "TEAM", "ROLE", "GEN", "AGENT NAME", "STATE", "HEALTH",
	"CTX%", "mCPU", "RSS", "DESK", "RUNTIME", "LLM",
}

// defaultHeaders is the default table: who the seat is, whether it is doing
// work, then which model. mCPU, RSS, DESK and RUNTIME stay selectable and in
// the wide set.
var defaultHeaders = []string{
	"WORKSPACE", "TEAM", "ROLE", "GEN", "AGENT NAME", "STATE", "HEALTH",
	"CTX%", "ACTIVE%", "LAST-ACTIVE", "AGE", "LLM",
}

func columnsOrFatal(t *testing.T, flag string, pref []string) []sessionColumn {
	t.Helper()
	cols, err := selectSessionColumns(flag, pref)
	if err != nil {
		t.Fatalf("selectSessionColumns(%q, %v): %v", flag, pref, err)
	}
	return cols
}

// With neither a flag nor a preference the table is the default order.
func TestColumnsDefaultOrder(t *testing.T) {
	got := headersOf(columnsOrFatal(t, "", nil))
	if !reflect.DeepEqual(got, defaultHeaders) {
		t.Errorf("default headers = %v, want %v", got, defaultHeaders)
	}
}

// The opt-in set decides which registered columns are in the default and
// defaultColumnNames decides their order. They must name the same columns, or
// one of them is stale.
func TestDefaultOrderAndOptInAgree(t *testing.T) {
	var fromOptIn []string
	for _, c := range sessionColumnRegistry {
		if !optInColumns[c.name] {
			fromOptIn = append(fromOptIn, c.name)
		}
	}
	a, b := slices.Clone(fromOptIn), slices.Clone(defaultColumnNames)
	slices.Sort(a)
	slices.Sort(b)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("columns not opt-in = %v, defaultColumnNames = %v", a, b)
	}
}

// --columns wins over display.session_columns, and the preference wins
// over the default.
func TestColumnsFlagOverridesPreference(t *testing.T) {
	pref := []string{"team", "role"}

	if got, want := headersOf(columnsOrFatal(t, "name", pref)), []string{"AGENT NAME"}; !reflect.DeepEqual(got, want) {
		t.Errorf("flag and preference: headers = %v, want %v (the flag)", got, want)
	}
	if got, want := headersOf(columnsOrFatal(t, "", pref)), []string{"TEAM", "ROLE"}; !reflect.DeepEqual(got, want) {
		t.Errorf("preference only: headers = %v, want %v", got, want)
	}
}

// The order the operator names is the order printed, in the header and in
// each row.
func TestColumnsOrderSignificant(t *testing.T) {
	cols := columnsOrFatal(t, "state,name", nil)
	if got, want := headersOf(cols), []string{"STATE", "AGENT NAME"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("headers = %v, want %v", got, want)
	}

	table := renderSessionTableCols([]api.Session{{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3",
	}}, cols)
	lines := strings.Split(strings.TrimRight(table, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("want a header and one row, got:\n%s", table)
	}
	if got, want := splitColumns(lines[0]), []string{"STATE", "AGENT NAME"}; !reflect.DeepEqual(got, want) {
		t.Errorf("printed header = %v, want %v", got, want)
	}
	if got, want := splitColumns(lines[1]), []string{"running", "agent-0"}; !reflect.DeepEqual(got, want) {
		t.Errorf("printed row = %v, want %v", got, want)
	}
}

// An unknown name is an error that names the offender, where it came from,
// and the valid names, not a silently dropped column.
func TestUnknownColumnRejected(t *testing.T) {
	_, err := selectSessionColumns("name,bogus", nil)
	if err == nil {
		t.Fatal("an unknown --columns name was accepted")
	}
	for _, want := range []string{"bogus", "--columns", "workspace", "wide"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("flag error %q should mention %q", err, want)
		}
	}

	_, err = selectSessionColumns("", []string{"name", "nope"})
	if err == nil {
		t.Fatal("an unknown display.session_columns name was accepted")
	}
	for _, want := range []string{"nope", "display.session_columns"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("preference error %q should mention %q", err, want)
		}
	}

	if _, err := selectSessionColumns("name,,state", nil); err == nil {
		t.Error("an empty column name was accepted")
	}
}

// wide is a named set that expands in place, so it can stand alone or sit
// beside other names.
func TestColumnsWideIsNamedSet(t *testing.T) {
	// wide is today's columns plus the ones that were added for it: TOUT, RATE, TIN, CR, CW, PROMPT, HIT%, LAST-ACTIVE, LAST-TURN, AGE, ACTIVE%, and the account figures (ruling i450c1113-3).
	wide := append(append([]string(nil), todaysHeaders...), "TOUT", "RATE", "TIN", "CR", "CW", "PROMPT", "HIT%", "LAST-ACTIVE", "LAST-TURN", "AGE", "ACTIVE%", "ACCOUNT", "7D%", "7D-RESET", "READ")
	if got := headersOf(columnsOrFatal(t, "wide", nil)); !reflect.DeepEqual(got, wide) {
		t.Errorf("wide = %v, want %v", got, wide)
	}

	got := headersOf(columnsOrFatal(t, "llm,wide", nil))
	want := append([]string{"LLM"}, wide...)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("llm,wide = %v, want %v (wide expands in place)", got, want)
	}

	// In the middle, not just at an end: the names after the set stay after it.
	got = headersOf(columnsOrFatal(t, "state,wide,llm", nil))
	want = append(append([]string{"STATE"}, wide...), "LLM")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("state,wide,llm = %v, want %v", got, want)
	}
}

// Both orders of the same pair print as named, so the result is neither
// the registry order nor an alphabetical one that one order happens to match.
func TestColumnsBothOrdersHonored(t *testing.T) {
	for _, flag := range []string{"name,state", "state,name"} {
		want := map[string][]string{
			"name,state": {"AGENT NAME", "STATE"},
			"state,name": {"STATE", "AGENT NAME"},
		}[flag]
		if got := headersOf(columnsOrFatal(t, flag, nil)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: headers = %v, want %v", flag, got, want)
		}
	}
}

// --columns is a sessions flag. On another resource it is refused before
// anything is dialed, so a typo does not look like a working listing.
func TestColumnsFlagRefusedForOtherResources(t *testing.T) {
	resolveFixture(t, false) // no HOME, MARVEL_SOCKET or flag from a live seat can be dialed
	cmd := getCmd()
	cmd.SetArgs([]string{"teams", "--columns", "name"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--columns") {
		t.Errorf("get teams --columns name: err = %v, want a --columns refusal", err)
	}
}

// An unknown name on the sessions command line fails before any dial.
func TestColumnsUnknownNameRefusedByGetSessions(t *testing.T) {
	resolveFixture(t, false) // no HOME, MARVEL_SOCKET or flag from a live seat can be dialed
	cmd := getCmd()
	cmd.SetArgs([]string{"sessions", "--columns", "name,bogus"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Errorf("get sessions --columns name,bogus: err = %v, want an unknown-column error", err)
	}
}

// The preference is read from display.session_columns in the client
// config, and a flag still outranks it.
func TestColumnsPreferenceFromClientConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := config.Save(&config.Config{
		Display: config.Display{SessionColumns: []string{"team", "name"}},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	cols, err := loadSessionColumns("")
	if err != nil {
		t.Fatalf("loadSessionColumns: %v", err)
	}
	if got, want := headersOf(cols), []string{"TEAM", "AGENT NAME"}; !reflect.DeepEqual(got, want) {
		t.Errorf("from config: headers = %v, want %v", got, want)
	}

	cols, err = loadSessionColumns("state")
	if err != nil {
		t.Fatalf("loadSessionColumns with flag: %v", err)
	}
	if got, want := headersOf(cols), []string{"STATE"}; !reflect.DeepEqual(got, want) {
		t.Errorf("flag over config: headers = %v, want %v", got, want)
	}
}

// The column was HOME. The old name still selects it, in a flag or a saved
// preference, because an unknown column name is an error.
func TestColumnHomeStillAcceptedAsAlias(t *testing.T) {
	for name, cols := range map[string][]sessionColumn{
		"flag":       columnsOrFatal(t, "home", nil),
		"preference": columnsOrFatal(t, "", []string{"home"}),
	} {
		if len(cols) != 1 || cols[0].name != "authhome" {
			t.Errorf("%s: home selected %v, want the authhome column", name, headersOf(cols))
		}
	}
}

// The header says which home it is: the one that selects the login.
func TestServiceHeaderIsAuthhome(t *testing.T) {
	want := []string{"RUNTIME", "BACKEND", "CRED", "AUTHHOME", "LOGIN"}
	if got := headersOf(columnsOrFatal(t, "service", nil)); !reflect.DeepEqual(got, want) {
		t.Errorf("service headers = %v, want %v", got, want)
	}
}
