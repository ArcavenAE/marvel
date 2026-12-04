package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

func readUsageFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return raw
}

func windowNamed(t *testing.T, ws []api.AccountWindow, name string) api.AccountWindow {
	t.Helper()
	for _, w := range ws {
		if w.Name == name {
			return w
		}
	}
	names := make([]string, len(ws))
	for i, w := range ws {
		names[i] = w.Name
	}
	t.Fatalf("no window %q in %v", name, names)
	return api.AccountWindow{}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return v
}

// An account with no rate-limit windows and a monthly spend limit (the
// Enterprise shape) gives one window, in dollars, with no percentage: a dollar
// window does not bind, gate or alert (director ruling 01M8SN5CPT).
func TestUsageSpendOnlyAccountGivesAMonthlySpendWindow(t *testing.T) {
	ws, err := windowsFromUsage(readUsageFixture(t, "get_usage-spend-only.json"))
	if err != nil {
		t.Fatalf("windowsFromUsage: %v", err)
	}
	if len(ws) != 1 {
		t.Fatalf("got %d windows, want exactly the monthly_spend window (five_hour and seven_day are null): %+v", len(ws), ws)
	}
	w := ws[0]
	if w.Name != "monthly_spend" || w.Unit != "usd" || w.Kind != api.KindFixed || w.Duration != "month" || w.Source != sourceControlRequest {
		t.Errorf("window = %+v, want monthly_spend, unit usd, kind fixed, duration month, source %s", w, sourceControlRequest)
	}
	if w.Used == nil || *w.Used != 12345.67 || w.Limit == nil || *w.Limit != 25000 {
		t.Errorf("used and limit = %v and %v, want 12345.67 and 25000 (minor units scaled by decimal_places 2)", w.Used, w.Limit)
	}
	if w.UsedPercent != nil {
		t.Errorf("used_percent = %v, want none: no percentage is derived from a dollar window", *w.UsedPercent)
	}
	if !w.ResetsAt.IsZero() {
		t.Errorf("resets_at = %v, want none: the calendar reset comes from the declared schedule", w.ResetsAt)
	}
}

// A Max login gives a seven_day window and one window per limits[] entry named
// from its kind and scope, and no five_hour window when that block is null.
func TestUsageWeeklyScopedWindowIsSeparateAndNoFiveHour(t *testing.T) {
	ws, err := windowsFromUsage(readUsageFixture(t, "get_usage-weekly-scoped.json"))
	if err != nil {
		t.Fatalf("windowsFromUsage: %v", err)
	}
	for _, w := range ws {
		if w.Name == "five_hour" {
			t.Errorf("a five_hour window came out of a null five_hour block: %+v", w)
		}
		if w.Source != sourceControlRequest {
			t.Errorf("window %q source = %q, want %q", w.Name, w.Source, sourceControlRequest)
		}
	}
	week := windowNamed(t, ws, "seven_day")
	if week.UsedPercent == nil || *week.UsedPercent != 71 || week.Kind != api.KindRolling || week.Duration != "7d" {
		t.Errorf("seven_day = %+v, want 71 percent, rolling, 7d", week)
	}
	scoped := windowNamed(t, ws, "weekly_scoped_fable")
	if scoped.UsedPercent == nil || *scoped.UsedPercent != 0 {
		t.Errorf("weekly_scoped_fable percent = %v, want 0", scoped.UsedPercent)
	}
	if want := mustTime(t, "2026-11-25T02:00:00Z"); !scoped.ResetsAt.Equal(want) {
		t.Errorf("weekly_scoped_fable resets_at = %v, want %v", scoped.ResetsAt, want)
	}
	all := windowNamed(t, ws, "weekly_all")
	if all.UsedPercent == nil || *all.UsedPercent != 71 {
		t.Errorf("weekly_all percent = %v, want 71", all.UsedPercent)
	}
}

// resets_at jitters on one instant across reads (finding-marvel-s8ej): the
// parser lands both spellings of one window on the same second, so the series
// does not read the jitter as a rollover.
func TestUsageResetJitterLandsOnOneSecond(t *testing.T) {
	read := func(resets string) time.Time {
		raw := `{"rate_limits_available":true,"five_hour":null,"seven_day":{"utilization":10,"resets_at":"` + resets + `"}}`
		ws, err := windowsFromUsage([]byte(raw))
		if err != nil || len(ws) != 1 {
			t.Fatalf("windowsFromUsage(%s) = %+v, %v", resets, ws, err)
		}
		return ws[0].ResetsAt
	}
	early, late := read("2026-11-25T01:59:59.950+00:00"), read("2026-11-25T02:00:00.436+00:00")
	if !early.Equal(late) {
		t.Errorf("one window read as %v and %v: the jitter was kept", early, late)
	}
	if want := mustTime(t, "2026-11-25T02:00:00Z"); !early.Equal(want) {
		t.Errorf("resets_at = %v, want %v", early, want)
	}
}

func TestResetsAgreeWithinOneSecond(t *testing.T) {
	base := mustTime(t, "2026-11-25T02:00:00Z")
	for _, c := range []struct {
		name string
		b    time.Time
		want bool
	}{
		{"same", base, true},
		{"900ms apart", base.Add(900 * time.Millisecond), true},
		{"900ms before", base.Add(-900 * time.Millisecond), true},
		{"exactly one second", base.Add(time.Second), true},
		{"one second and a bit", base.Add(1100 * time.Millisecond), false},
		{"a week apart", base.Add(7 * 24 * time.Hour), false},
	} {
		if got := resetsAgree(base, c.b); got != c.want {
			t.Errorf("%s: resetsAgree = %v, want %v", c.name, got, c.want)
		}
	}
	if resetsAgree(time.Time{}, base) || resetsAgree(base, time.Time{}) {
		t.Errorf("a missing reset agreed with a real one")
	}
}

// No reader may require seven_day_breakdown or window_started_at: the block
// dropped out after a reset on one host and was back on the next read.
func TestUsageDoesNotNeedTheBreakdownBlock(t *testing.T) {
	const head = `{"rate_limits_available":true,"five_hour":null,"seven_day":{"utilization":12,"resets_at":"2026-11-29T23:00:00+00:00"}`
	for name, tail := range map[string]string{
		"absent":  `}`,
		"null":    `,"seven_day_breakdown":null}`,
		"present": `,"seven_day_breakdown":{"window_started_at":"2026-11-22T23:00:00+00:00"}}`,
	} {
		ws, err := windowsFromUsage([]byte(head + tail))
		if err != nil || len(ws) != 1 || ws[0].Name != "seven_day" || ws[0].UsedPercent == nil || *ws[0].UsedPercent != 12 {
			t.Errorf("breakdown %s: windows = %+v, err = %v, want the one seven_day window at 12", name, ws, err)
		}
	}
}

func TestUsageUnavailableAndNullBlocksGiveNoWindows(t *testing.T) {
	for name, raw := range map[string]string{
		"rate limits unavailable": `{"rate_limits_available":false,"five_hour":{"utilization":50,"resets_at":"2026-11-25T02:00:00+00:00"}}`,
		"all null":                `{"rate_limits_available":true,"five_hour":null,"seven_day":null,"extra_usage":null,"limits":[]}`,
		"empty object":            `{}`,
	} {
		ws, err := windowsFromUsage([]byte(raw))
		if err != nil || len(ws) != 0 {
			t.Errorf("%s: windows = %+v, err = %v, want none and no error", name, ws, err)
		}
	}
	// The control: the same shape with the flag true and a window present reads.
	ws, err := windowsFromUsage([]byte(`{"rate_limits_available":true,"seven_day":{"utilization":5,"resets_at":"2026-11-25T02:00:00+00:00"}}`))
	if err != nil || len(ws) != 1 {
		t.Errorf("control: windows = %+v, err = %v, want the one seven_day window", ws, err)
	}
}

// An unfamiliar block costs only its own window; a figure out of range is not
// a reading; text that is not JSON is an error.
func TestUsageToleratesUnfamiliarShapes(t *testing.T) {
	ws, err := windowsFromUsage([]byte(`{"rate_limits_available":true,
		"five_hour":"soon",
		"seven_day":{"utilization":250,"resets_at":"2026-11-25T02:00:00+00:00"},
		"limits":[{"kind":"weekly_all","percent":-1,"resets_at":"2026-11-25T02:00:00+00:00"}]}`))
	if err != nil {
		t.Fatalf("unfamiliar shapes: error %v, want none", err)
	}
	if len(ws) != 1 || ws[0].Name != "seven_day" || ws[0].UsedPercent == nil || *ws[0].UsedPercent != 100 {
		t.Errorf("windows = %+v, want only seven_day, clamped to 100 (a limit reached), with the string block and the negative figure left out", ws)
	}
	if _, err := windowsFromUsage([]byte("not json")); err == nil {
		t.Errorf("text that is not JSON gave no error")
	}
}

func proof(home string, loggedIn bool, digest string) usageProof {
	return usageProof{Home: home, LoggedIn: loggedIn, Digest: digest}
}

func TestUsageReadingWithMatchingProofsIsStored(t *testing.T) {
	raw := readUsageFixture(t, "get_usage-weekly-scoped.json")
	p := proof("/h/mike", true, "d1")
	ws, an, err := checkUsageReading(raw, "/h/mike", p, p)
	if err != nil || an != nil {
		t.Fatalf("matching proofs: anomaly %+v, err %v, want neither", an, err)
	}
	if len(ws) == 0 {
		t.Errorf("matching proofs stored no windows")
	}
}

// A reading whose proofs fail is refused with one anomaly that names the
// reason and carries both proofs, and nothing is stored.
func TestUsageReadingWithAFailedProofIsRefusedWithOneAnomaly(t *testing.T) {
	raw := readUsageFixture(t, "get_usage-weekly-scoped.json")
	for _, c := range []struct {
		name          string
		expected      string
		before, after usageProof
		reason        string
	}{
		{"the digests differ", "/h/mike", proof("/h/mike", true, "d1"), proof("/h/mike", true, "d2"), "proof-mismatch"},
		{"logged out before", "/h/mike", proof("/h/mike", false, "d1"), proof("/h/mike", true, "d1"), "not-logged-in"},
		{"logged out after", "/h/mike", proof("/h/mike", true, "d1"), proof("/h/mike", false, "d1"), "not-logged-in"},
		{"the default directory reports logged out", "/Users/u/.claude", proof("/Users/u/.claude", false, "d1"), proof("/Users/u/.claude", false, "d1"), "not-logged-in"},
		{"a trailing slash is another spelling", "/h/mike", proof("/h/mike/", true, "d1"), proof("/h/mike/", true, "d1"), "home-mismatch"},
		{"a different home", "/h/mike", proof("/h/other", true, "d1"), proof("/h/other", true, "d1"), "home-mismatch"},
		{"several faults give one anomaly", "/h/mike", proof("/h/x", false, "d1"), proof("/h/y", false, "d2"), "not-logged-in"},
	} {
		ws, an, err := checkUsageReading(raw, c.expected, c.before, c.after)
		if err != nil {
			t.Errorf("%s: error %v", c.name, err)
			continue
		}
		if len(ws) != 0 {
			t.Errorf("%s: stored %d windows, want nothing stored", c.name, len(ws))
		}
		if an == nil {
			t.Errorf("%s: no anomaly, want reason %q", c.name, c.reason)
			continue
		}
		if an.Reason != c.reason || an.ExpectedHome != c.expected || an.Before != c.before || an.After != c.after {
			t.Errorf("%s: anomaly = %+v, want reason %q with expected home %q and both proofs", c.name, an, c.reason, c.expected)
		}
	}
}

// A proof that names no login proves nothing: with an expected home of "" and
// both proofs reporting "", the homes agree only because both are empty, and a
// digest of "" on both sides agrees only because nothing was read. Each is
// refused as its own reason, with one anomaly and nothing stored (review
// 6185536694 on marvel#1704, finding F1).
func TestUsageReadingRefusesAnIdentityThatComparedNothing(t *testing.T) {
	raw := readUsageFixture(t, "get_usage-weekly-scoped.json")
	for _, c := range []struct {
		name          string
		expected      string
		before, after usageProof
		reason        string
	}{
		{"an empty expected home with both proofs empty", "", proof("", true, "d1"), proof("", true, "d1"), "no-expected-home"},
		{"an empty expected home and proofs that name a home", "", proof("/h/mike", true, "d1"), proof("/h/mike", true, "d1"), "no-expected-home"},
		{"both digests empty", "/h/mike", proof("/h/mike", true, ""), proof("/h/mike", true, ""), "no-digest"},
		{"the digest before is empty", "/h/mike", proof("/h/mike", true, ""), proof("/h/mike", true, "d1"), "no-digest"},
		{"the digest after is empty", "/h/mike", proof("/h/mike", true, "d1"), proof("/h/mike", true, ""), "no-digest"},
	} {
		ws, an, err := checkUsageReading(raw, c.expected, c.before, c.after)
		if err != nil {
			t.Errorf("%s: error %v", c.name, err)
			continue
		}
		if len(ws) != 0 {
			t.Errorf("%s: stored %d windows, want nothing stored", c.name, len(ws))
		}
		if an == nil {
			t.Errorf("%s: no anomaly, want reason %q", c.name, c.reason)
			continue
		}
		if an.Reason != c.reason || an.ExpectedHome != c.expected || an.Before != c.before || an.After != c.after {
			t.Errorf("%s: anomaly = %+v, want reason %q with expected home %q and both proofs", c.name, an, c.reason, c.expected)
		}
	}
}

// Control: proofs that report an empty home against a named expected home are
// still a home mismatch, and logged out still comes first.
func TestUsageReadingKeepsItsOrderForEmptyProofHomes(t *testing.T) {
	raw := readUsageFixture(t, "get_usage-weekly-scoped.json")
	for _, c := range []struct {
		name          string
		before, after usageProof
		reason        string
	}{
		{"proofs with no home against a named one", proof("", true, "d1"), proof("", true, "d1"), "home-mismatch"},
		{"logged out is reported before an empty digest", proof("/h/mike", false, ""), proof("/h/mike", false, ""), "not-logged-in"},
	} {
		_, an, err := checkUsageReading(raw, "/h/mike", c.before, c.after)
		if err != nil || an == nil || an.Reason != c.reason {
			t.Errorf("%s: anomaly %+v err %v, want reason %q", c.name, an, err, c.reason)
		}
	}
}

// A body that cannot be read at all is an error, not an anomaly, and the
// proofs are not consulted for it.
func TestUsageReadingOfUnreadableTextIsAnErrorNotAnAnomaly(t *testing.T) {
	p := proof("/h/mike", true, "d1")
	ws, an, err := checkUsageReading([]byte("{"), "/h/mike", p, p)
	if err == nil || an != nil || len(ws) != 0 {
		t.Errorf("windows %+v, anomaly %+v, err %v: want an error and nothing else", ws, an, err)
	}
	if err != nil && strings.TrimSpace(err.Error()) == "" {
		t.Errorf("empty error text")
	}
}
