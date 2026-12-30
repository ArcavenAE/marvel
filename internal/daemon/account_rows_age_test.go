package daemon

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A fresh row carries how old its reading is, not only a stale one.
func TestAccountRowsFreshCarryTheReadingAge(t *testing.T) {
	t.Parallel()
	rd := api.NewAccountReadings()
	key := api.AccountKeyOf(accountSession("a", "claude"))
	rd.Record(key, []api.AccountWindow{{Name: "seven_day", UsedPercent: acctPct(40), ResetsAt: acctT0.Add(48 * time.Hour)}}, "ws/a", acctT0)
	rows := accountRows(rd, []api.Session{accountSession("a", "claude")}, acctT0.Add(3*time.Minute))
	if len(rows) != 1 || rows[0].Reading != "fresh" {
		t.Fatalf("rows = %+v, want one fresh row", rows)
	}
	if want := int64((3 * time.Minute).Seconds()); rows[0].ReadingAgeSeconds != want {
		t.Errorf("fresh age = %ds, want %ds", rows[0].ReadingAgeSeconds, want)
	}
}

// A window whose reset time has passed reads reset-passed, with the old
// percent kept as the last value and never as a current one.
func TestAccountRowsResetPassedReplacesTheState(t *testing.T) {
	t.Parallel()
	rd := api.NewAccountReadings()
	key := api.AccountKeyOf(accountSession("a", "claude"))
	reset := acctT0.Add(time.Hour)
	rd.Record(key, []api.AccountWindow{{Name: "five_hour", UsedPercent: acctPct(97), ResetsAt: reset}}, "ws/a", acctT0)
	now := reset.Add(5 * time.Minute)
	for _, level := range []int{0, 80} {
		rows := accountRowsAt(rd, []api.Session{accountSession("a", "claude")}, now, level)
		if len(rows) != 1 {
			t.Fatalf("rows = %+v, want one", rows)
		}
		if rows[0].State != "reset-passed" {
			t.Errorf("level %d: STATE = %q, want reset-passed", level, rows[0].State)
		}
		if rows[0].ResetsAt == nil || !rows[0].ResetsAt.Equal(reset) {
			t.Errorf("level %d: resets_at = %v, want %v", level, rows[0].ResetsAt, reset)
		}
	}
	// One minute before the reset it is not passed.
	rows := accountRows(rd, []api.Session{accountSession("a", "claude")}, reset.Add(-time.Minute))
	if rows[0].State == "reset-passed" {
		t.Errorf("STATE = reset-passed before the reset time")
	}
}

// An account with no reading says unknown, and carries no number.
func TestAccountRowsNoReadingIsUnknown(t *testing.T) {
	t.Parallel()
	rows := accountRows(api.NewAccountReadings(), []api.Session{accountSession("b", "claude")}, acctT0)
	if len(rows) != 1 || rows[0].State != "unknown" || rows[0].Observed != 0 || rows[0].ReadingAgeSeconds != 0 {
		t.Fatalf("rows = %+v, want one row STATE unknown with no value and no age", rows)
	}
}
