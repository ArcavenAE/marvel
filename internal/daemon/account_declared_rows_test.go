package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A declared account (I-690 AL4) has a get budgets row with no seat and no
// reading. It joins the row of a seat or a reading on the same login.

func declaredAcct(name, dir string) api.Account {
	a := api.Account{Name: name, Harness: "claude", Metered: true}
	if dir != "" {
		a.Env = map[string]string{"CLAUDE_CONFIG_DIR": dir}
	}
	return a
}

func TestADeclaredAccountWithNoSeatAndNoReadingHasOneUnknownRow(t *testing.T) {
	t.Parallel()
	rows := accountRowsWith(api.NewAccountReadings(), nil, []api.Account{declaredAcct("skippy-ultra", "/logins/skippy")}, acctT0, 0)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
	r := rows[0]
	if r.Dimension != api.DimAccountWindow || r.Reading != "none" || r.State != "unknown" || r.AccountWindow != "-" {
		t.Errorf("row = %+v, want account_window, reading none, state unknown, window -", r)
	}
	if r.Account != declaredAcct("skippy-ultra", "/logins/skippy").AccountKey().String() {
		t.Errorf("account = %q, want the key string", r.Account)
	}
	if !strings.Contains(r.Note, "skippy-ultra") {
		t.Errorf("note %q does not name the declared account", r.Note)
	}
	if r.Observed != 0 || r.ObservedPercent != nil || r.ResetsAt != nil {
		t.Errorf("an unknown row carries a number: %+v", r)
	}
}

func TestADeclaredAccountOnTheSameLoginAsASeatIsOneRow(t *testing.T) {
	t.Parallel()
	seat := accountSession("a", "claude")
	seat.Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/logins/skippy"}
	seat.BackendCredentialSource = api.BackendCredentialAmbient
	rows := accountRowsWith(api.NewAccountReadings(), []api.Session{seat}, []api.Account{declaredAcct("skippy-ultra", "/logins/skippy")}, acctT0, 0)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one row for the one login", rows)
	}
	if !strings.Contains(rows[0].Note, "skippy-ultra") {
		t.Errorf("note %q does not name the declared account", rows[0].Note)
	}
}

// Control: a window with a reading already has its rows; the declared name must
// not add a second unknown row beside them. Passes before the change.
func TestADeclaredAccountWithAReadingShowsTheReadingsWindows(t *testing.T) {
	t.Parallel()
	rd := api.NewAccountReadings()
	declared := declaredAcct("skippy-ultra", "/logins/skippy")
	rd.Record(declared.AccountKey(), []api.AccountWindow{
		{Name: "five_hour", UsedPercent: acctPct(12), ResetsAt: acctT0.Add(time.Hour)},
		{Name: "seven_day", UsedPercent: acctPct(40), ResetsAt: acctT0.Add(48 * time.Hour)},
	}, "ws/a", acctT0)
	rows := accountRowsWith(rd, nil, []api.Account{declared}, acctT0.Add(time.Minute), 0)
	if len(rows) != 2 || rows[0].AccountWindow != "five_hour" || rows[1].AccountWindow != "seven_day" {
		t.Fatalf("rows = %+v, want the two windows and no extra unknown row", rows)
	}
	for _, r := range rows {
		if r.State == "unknown" {
			t.Errorf("a window with a reading reads unknown: %+v", r)
		}
	}
}

func TestTwoDeclaredAccountsOnTwoLoginsAreTwoRowsInKeyOrder(t *testing.T) {
	t.Parallel()
	rows := accountRowsWith(api.NewAccountReadings(), nil, []api.Account{
		declaredAcct("b-login", "/logins/b"),
		declaredAcct("a-login", "/logins/a"),
	}, acctT0, 0)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want two", rows)
	}
	if !strings.Contains(rows[0].Note, "a-login") || !strings.Contains(rows[1].Note, "b-login") {
		t.Errorf("notes = %q, %q; want a-login then b-login", rows[0].Note, rows[1].Note)
	}
}

// Control: with nothing declared the rows are what they were.
func TestNoDeclaredAccountsLeavesTheRowsAsTheyWere(t *testing.T) {
	t.Parallel()
	sessions := []api.Session{accountSession("a", "claude")}
	rd := api.NewAccountReadings()
	want := accountRowsAt(rd, sessions, acctT0, 0)
	got := accountRowsWith(rd, sessions, nil, acctT0, 0)
	if len(got) != len(want) || (len(got) == 1 && got[0] != want[0]) {
		t.Fatalf("rows = %+v, want %+v", got, want)
	}
}
