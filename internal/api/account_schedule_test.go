package api

import (
	"strings"
	"testing"
	"time"
)

// Declared schedules (I-690 AL10): an account may carry windows whose reset
// marvel computes with no reading.

func TestADeclaredWindowParsesFromYAMLAndTOML(t *testing.T) {
	t.Parallel()
	m, err := parseAccounts(t, `accounts:
- name: enterprise
  harness: claude
  metered: false
  windows:
  - name: monthly_spend
    kind: fixed
    duration: month
    unit: usd
`)
	if err != nil {
		t.Fatalf("parse yaml: %v", err)
	}
	if len(m.Accounts) != 1 || len(m.Accounts[0].Windows) != 1 {
		t.Fatalf("accounts = %+v, want one account with one window", m.Accounts)
	}
	if w := m.Accounts[0].Windows[0]; w.Name != "monthly_spend" || w.Kind != "fixed" || w.Duration != "month" || w.Unit != "usd" {
		t.Errorf("window = %+v", w)
	}
	m, err = ParseManifestBytes([]byte("[workspace]\nname = \"demo\"\n\n[[account]]\nname = \"enterprise\"\nharness = \"claude\"\n\n[[account.window]]\nname = \"monthly_spend\"\nduration = \"month\"\n"))
	if err != nil {
		t.Fatalf("parse toml: %v", err)
	}
	if len(m.Accounts[0].Windows) != 1 || m.Accounts[0].Windows[0].Duration != "month" {
		t.Fatalf("toml accounts = %+v", m.Accounts)
	}
}

func TestADeclaredWindowIsRefusedWhenMarvelCannotComputeItsReset(t *testing.T) {
	t.Parallel()
	for name, win := range map[string]string{
		"a rolling window has no schedule": "{name: five_hour, kind: rolling, duration: 5h}",
		"an unsupported duration":          "{name: weekly, duration: week}",
		"no duration":                      "{name: monthly_spend}",
		"no name":                          "{duration: month}",
	} {
		_, err := parseAccounts(t, "accounts:\n- name: e\n  harness: claude\n  windows:\n  - "+win+"\n")
		if err == nil || !strings.Contains(err.Error(), "window") {
			t.Errorf("%s: err = %v, want a refusal that names the window", name, err)
		}
	}
	_, err := parseAccounts(t, "accounts:\n- name: e\n  harness: claude\n  windows:\n  - {name: m, duration: month}\n  - {name: m, duration: day}\n")
	if err == nil || !strings.Contains(err.Error(), "duplicated") {
		t.Errorf("a repeated window name: err = %v, want duplicated", err)
	}
}

// The reset instants of the fixed calendar windows, in UTC.
func TestScheduledResetAtTheMonthAndDayBoundaries(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC)
	for _, tc := range []struct {
		duration   string
		next, last time.Time
	}{
		{"month", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		{"day", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)},
	} {
		next, last, err := ScheduledReset(tc.duration, now)
		if err != nil || !next.Equal(tc.next) || !last.Equal(tc.last) {
			t.Errorf("%s at %s: next %v last %v err %v, want next %v last %v", tc.duration, now, next, last, err, tc.next, tc.last)
		}
	}
	// On the boundary itself the window has just reset.
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	next, last, _ := ScheduledReset("month", at)
	if !last.Equal(at) || !next.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("on the boundary: next %v last %v", next, last)
	}
	// A clock in another zone is read in UTC: 20:00 on 31 December at UTC-5 is
	// already 1 January in UTC, so the window reset an hour ago.
	est := time.FixedZone("x", -5*3600)
	next, last, _ = ScheduledReset("month", time.Date(2026, 12, 31, 20, 0, 0, 0, est))
	if !last.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) || !next.Equal(time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("other zone: next %v last %v", next, last)
	}
	// A year end at UTC.
	next, _, _ = ScheduledReset("month", time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC))
	if !next.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("year end: next %v", next)
	}
	if _, _, err := ScheduledReset("week", now); err == nil {
		t.Error("an unsupported duration must be an error")
	}
}
