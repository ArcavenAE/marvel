package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The generic window (I-690 AL9): an account window may also carry a length, a
// kind, a unit, a figure and a limit in that unit, and where the figure came
// from. Every new field is optional. These tests read the fields through JSON,
// the form the daemon RPC and the day files carry, so they compile on a tree
// that has not got the fields and fail on an assertion there.

const genericWindowJSON = `{"name":"two_hour","used_percent":41,"duration":"2h","kind":"rolling","unit":"percent","used":41,"limit":100,"source":"rollout"}`

var genericKeys = map[string]any{
	"duration": "2h", "kind": "rolling", "unit": "percent", "used": 41.0, "limit": 100.0, "source": "rollout",
}

func genericWindow(t *testing.T) AccountWindow {
	t.Helper()
	var w AccountWindow
	if err := json.Unmarshal([]byte(genericWindowJSON), &w); err != nil {
		t.Fatalf("decode window: %v", err)
	}
	return w
}

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return m
}

func wantGeneric(t *testing.T, where string, m map[string]any) {
	t.Helper()
	for k, want := range genericKeys {
		if got := m[k]; got != want {
			t.Errorf("%s: %s = %v, want %v (record %v)", where, k, got, want, m)
		}
	}
}

func TestAWindowCarriesTheGenericFieldsThroughJSON(t *testing.T) {
	t.Parallel()
	wantGeneric(t, "window", asMap(t, genericWindow(t)))
}

func TestTheSeriesKeepsTheGenericFieldsOfAWindow(t *testing.T) {
	t.Parallel()
	s := NewAccountSeries("kinu", DefaultSeriesRetention)
	k := seriesKey()
	s.Append(k, []AccountWindow{genericWindow(t)}, "ws/a", seriesT0)
	got := s.Samples(k, "two_hour", time.Time{}, time.Time{})
	if len(got) != 1 {
		t.Fatalf("samples = %d, want 1", len(got))
	}
	wantGeneric(t, "sample", asMap(t, got[0]))
}

func TestTheGenericFieldsSurviveARestartOfTheSeries(t *testing.T) {
	dir := t.TempDir()
	k := seriesKey()
	before := attachedSeries(t, dir, seriesT0)
	before.Append(k, []AccountWindow{genericWindow(t)}, "ws/a", seriesT0)

	after := attachedSeries(t, dir, seriesT0.Add(time.Hour))
	got := after.Samples(k, "two_hour", time.Time{}, time.Time{})
	if len(got) != 1 {
		t.Fatalf("samples after a restart = %d, want 1", len(got))
	}
	wantGeneric(t, "sample after a restart", asMap(t, got[0]))
}

// A restart seeds the newest-reading store from the series (Newest), so the
// rebuilt window must carry the fields too, or a reloaded account would read
// as a bare percentage until its next live report.
func TestTheNewestReadingRebuiltFromTheSeriesKeepsTheGenericFields(t *testing.T) {
	dir := t.TempDir()
	k := seriesKey()
	before := attachedSeries(t, dir, seriesT0)
	before.Append(k, []AccountWindow{genericWindow(t)}, "ws/a", seriesT0)

	after := attachedSeries(t, dir, seriesT0.Add(time.Hour))
	newest := after.Newest()
	if len(newest) != 1 || len(newest[0].Windows) != 1 {
		t.Fatalf("newest = %+v, want one account with one window", newest)
	}
	wantGeneric(t, "rebuilt window", asMap(t, newest[0].Windows[0]))
}

func TestTheNewestReadingStoreKeepsTheGenericFields(t *testing.T) {
	t.Parallel()
	a := NewAccountReadings()
	k := seriesKey()
	if !a.Record(k, []AccountWindow{genericWindow(t)}, "ws/a", seriesT0) {
		t.Fatal("reading was not stored")
	}
	r, _ := a.Reading(k, seriesT0)
	if len(r.Windows) != 1 {
		t.Fatalf("windows = %+v", r.Windows)
	}
	wantGeneric(t, "stored window", asMap(t, r.Windows[0]))
}

// Compatibility, the two halves of the ticket. These two pass before the
// change and must keep passing: they are controls, not red tests.

// A window with none of the new fields encodes as it did before AL9, so an old
// reader of a new daemon's answer sees nothing it does not know.
func TestAWindowWithNoGenericFieldsEncodesAsBefore(t *testing.T) {
	t.Parallel()
	m := asMap(t, pctWin("five_hour", 10, seriesT0))
	for k := range m {
		switch k {
		case "name", "used_percent", "resets_at":
		default:
			t.Errorf("unexpected key %q in a window with no generic fields: %v", k, m)
		}
	}
}

// An old client decodes a new window: the shape it knows is the pre-AL9 shape,
// and a decoder that is not strict ignores the rest.
func TestAnOldClientStillReadsANewWindow(t *testing.T) {
	t.Parallel()
	type legacyWindow struct {
		Name        string    `json:"name"`
		UsedPercent *float64  `json:"used_percent,omitempty"`
		ResetsAt    time.Time `json:"resets_at,omitempty"`
	}
	var old legacyWindow
	if err := json.Unmarshal([]byte(genericWindowJSON), &old); err != nil {
		t.Fatalf("old client decode: %v", err)
	}
	if old.Name != "two_hour" || old.UsedPercent == nil || *old.UsedPercent != 41 {
		t.Fatalf("old client read %+v", old)
	}
}

// A day file written before AL9 still loads.
func TestADayFileWrittenBeforeTheGenericFieldsStillLoads(t *testing.T) {
	dir := t.TempDir()
	day := seriesT0.UTC().Format(seriesDayLayout) + seriesDaySuffix
	line := `{"key":{"harness":"claude","backend":"` + BackendDefaultName + `"},"sample":{"cluster":"kinu","account":"x","window":"five_hour","used_percent":10,"at":"2026-11-10T12:00:00Z","session":"ws/a"}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, day), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	s := attachedSeries(t, dir, seriesT0.Add(time.Minute))
	got := s.Samples(seriesKey(), "five_hour", time.Time{}, time.Time{})
	if len(got) != 1 || pctOf(got[0]) != 10 {
		t.Fatalf("samples = %+v, want the one pre-AL9 reading", got)
	}
}

// A window in dollars carries used and limit and no percentage (director ruling
// 01M8SN5CPT: no derived percent). The stores keep it, since a window is kept
// for what it says. A percentage that is absent is absent, never zero.

const spendWindowJSON = `{"name":"spend_limit","duration":"month","kind":"fixed","unit":"usd","used":12.5,"limit":50,"source":"statusline"}`

const spendNoLimitJSON = `{"name":"spend_limit","unit":"usd","used":12.5,"source":"statusline"}`

func windowOf(t *testing.T, text string) AccountWindow {
	t.Helper()
	var w AccountWindow
	if err := json.Unmarshal([]byte(text), &w); err != nil {
		t.Fatalf("decode window: %v", err)
	}
	return w
}

func wantNoKey(t *testing.T, where string, m map[string]any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if v, ok := m[k]; ok {
			t.Errorf("%s: %s = %v, want it absent (record %v)", where, k, v, m)
		}
	}
}

func TestTheReadingStoreKeepsADollarWindowWithNoPercent(t *testing.T) {
	t.Parallel()
	a := NewAccountReadings()
	k := seriesKey()
	if !a.Record(k, []AccountWindow{windowOf(t, spendWindowJSON)}, "ws/a", seriesT0) {
		t.Fatal("a window with used and limit and no percent was not stored")
	}
	r, _ := a.Reading(k, seriesT0)
	if len(r.Windows) != 1 {
		t.Fatalf("windows = %+v, want the spend window", r.Windows)
	}
	m := asMap(t, r.Windows[0])
	if m["used"] != 12.5 || m["limit"] != 50.0 || m["unit"] != "usd" {
		t.Errorf("stored window = %v", m)
	}
	wantNoKey(t, "stored window", m, "used_percent")
}

func TestTheReadingStoreKeepsADollarWindowWithNoLimit(t *testing.T) {
	t.Parallel()
	a := NewAccountReadings()
	k := seriesKey()
	if !a.Record(k, []AccountWindow{windowOf(t, spendNoLimitJSON)}, "ws/a", seriesT0) {
		t.Fatal("a window with used and no limit was not stored")
	}
	r, _ := a.Reading(k, seriesT0)
	if len(r.Windows) != 1 {
		t.Fatalf("windows = %+v, want the spend window", r.Windows)
	}
	m := asMap(t, r.Windows[0])
	if m["used"] != 12.5 {
		t.Errorf("stored window = %v", m)
	}
	wantNoKey(t, "stored window", m, "used_percent", "limit")
}

func TestTheUnstampedStoreKeepsADollarWindowToo(t *testing.T) {
	t.Parallel()
	a := NewAccountReadings()
	if !a.RecordUnstamped(seriesKey(), []AccountWindow{windowOf(t, spendWindowJSON)}, "ws/a", seriesT0) {
		t.Fatal("an unstamped dollar window was not stored")
	}
}

// Control: a window that says nothing, no percent and no used figure, is still
// not a reading. A limit alone says nothing either.
func TestAWindowWithNeitherPercentNorUsedIsStillDropped(t *testing.T) {
	t.Parallel()
	a := NewAccountReadings()
	for _, text := range []string{`{"name":"x"}`, `{"name":"x","unit":"usd","limit":50}`, `{"name":"x","used":-1}`} {
		if a.Record(seriesKey(), []AccountWindow{windowOf(t, text)}, "ws/a", seriesT0) {
			t.Errorf("%s was stored", text)
		}
	}
}

// A dollar window never binds: bindingWindow needs a percentage at or over 100.
// Like the delta test below, it passes before the change (nothing is stored
// yet) and guards the change that makes the store keep the window.
func TestADollarWindowAtItsLimitDoesNotBindTheAccount(t *testing.T) {
	t.Parallel()
	a := NewAccountReadings()
	k := seriesKey()
	over := `{"name":"spend_limit","unit":"usd","used":60,"limit":50,"source":"statusline","resets_at":"2026-11-10T20:00:00Z"}`
	a.Record(k, []AccountWindow{windowOf(t, over)}, "ws/a", seriesT0)
	r, state := a.Reading(k, seriesT0)
	if prov, change, _ := EvaluateLimit(nil, k, r, state, seriesT0); prov != nil || change != LimitUnchanged {
		t.Fatalf("a spend window past its limit changed the account: %+v %v", prov, change)
	}
}

func TestTheSeriesKeepsADollarSampleWithNoPercent(t *testing.T) {
	t.Parallel()
	s := NewAccountSeries("kinu", DefaultSeriesRetention)
	k := seriesKey()
	s.Append(k, []AccountWindow{windowOf(t, spendWindowJSON)}, "ws/a", seriesT0)
	got := s.Samples(k, "spend_limit", time.Time{}, time.Time{})
	if len(got) != 1 {
		t.Fatalf("samples = %d, want 1", len(got))
	}
	m := asMap(t, got[0])
	if m["used"] != 12.5 || m["limit"] != 50.0 {
		t.Errorf("sample = %v", m)
	}
	wantNoKey(t, "sample", m, "used_percent")
}

func TestADollarSampleWithNoPercentSurvivesARestartAndRebuildsTheReading(t *testing.T) {
	dir := t.TempDir()
	k := seriesKey()
	before := attachedSeries(t, dir, seriesT0)
	before.Append(k, []AccountWindow{windowOf(t, spendWindowJSON)}, "ws/a", seriesT0)

	after := attachedSeries(t, dir, seriesT0.Add(time.Hour))
	got := after.Samples(k, "spend_limit", time.Time{}, time.Time{})
	if len(got) != 1 {
		t.Fatalf("samples after a restart = %d, want 1", len(got))
	}
	wantNoKey(t, "sample after a restart", asMap(t, got[0]), "used_percent")
	newest := after.Newest()
	if len(newest) != 1 || len(newest[0].Windows) != 1 {
		t.Fatalf("newest = %+v", newest)
	}
	m := asMap(t, newest[0].Windows[0])
	if m["used"] != 12.5 {
		t.Errorf("rebuilt window = %v", m)
	}
	wantNoKey(t, "rebuilt window", m, "used_percent")
}

// A sample with no percent is not an end of a run's delta: the difference is
// unknown, and no percent is invented for either end.
func TestADeltaOverADollarWindowIsUnknown(t *testing.T) {
	t.Parallel()
	s := NewAccountSeries("kinu", DefaultSeriesRetention)
	k := seriesKey()
	s.Append(k, []AccountWindow{windowOf(t, spendWindowJSON)}, "ws/a", seriesT0)
	later := `{"name":"spend_limit","unit":"usd","used":20,"limit":50,"source":"statusline"}`
	s.Append(k, []AccountWindow{windowOf(t, later)}, "ws/a", seriesT0.Add(10*time.Minute))
	d := s.Delta(k, "spend_limit", seriesT0, seriesT0.Add(10*time.Minute))
	if d.Delta != nil || d.StartPercent != nil || d.EndPercent != nil {
		t.Fatalf("delta over a window with no percent = %+v, want all unknown", d)
	}
}

// Two dollar readings that differ only in the figure are two readings, not the
// repeat the series drops within a minute.
func TestTwoDollarReadingsThatDifferInUsedAreNotARepeat(t *testing.T) {
	t.Parallel()
	s := NewAccountSeries("kinu", DefaultSeriesRetention)
	k := seriesKey()
	s.Append(k, []AccountWindow{windowOf(t, spendWindowJSON)}, "ws/a", seriesT0)
	later := `{"name":"spend_limit","unit":"usd","used":13,"limit":50,"source":"statusline"}`
	s.Append(k, []AccountWindow{windowOf(t, later)}, "ws/a", seriesT0.Add(10*time.Second))
	if got := s.Samples(k, "spend_limit", time.Time{}, time.Time{}); len(got) != 2 {
		t.Fatalf("samples = %d, want 2", len(got))
	}
}

// Known limit, pinned so it is read as a hazard and not as a guarantee: an old
// client decodes a sample that has no percentage into a float64 field, which
// reads 0. A dollar window therefore shows 0% to a client or a daemon from
// before this change (a downgrade, or an older CLI) until the sample ages out
// of the series. It does not bind: binding needs 100 or more, and no ruling
// covers spend.
func TestAnOldClientReadsADollarSampleAsZeroPercent(t *testing.T) {
	t.Parallel()
	s := NewAccountSeries("kinu", DefaultSeriesRetention)
	k := seriesKey()
	s.Append(k, []AccountWindow{windowOf(t, spendWindowJSON)}, "ws/a", seriesT0)
	got := s.Samples(k, "spend_limit", time.Time{}, time.Time{})
	if len(got) != 1 {
		t.Fatalf("samples = %d, want 1", len(got))
	}
	b, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	type legacySample struct {
		Window      string  `json:"window"`
		UsedPercent float64 `json:"used_percent"`
	}
	var old legacySample
	if err := json.Unmarshal(b, &old); err != nil {
		t.Fatalf("old client decode: %v", err)
	}
	if old.Window != "spend_limit" || old.UsedPercent != 0 {
		t.Fatalf("old client read %+v, want the window with 0 percent", old)
	}
}
