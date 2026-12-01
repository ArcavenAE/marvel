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
	line := `{"key":{"Harness":"claude","Backend":"` + BackendDefaultName + `"},"sample":{"cluster":"kinu","account":"x","window":"five_hour","used_percent":10,"at":"2026-11-10T12:00:00Z","session":"ws/a"}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, day), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	s := attachedSeries(t, dir, seriesT0.Add(time.Minute))
	got := s.Samples(seriesKey(), "five_hour", time.Time{}, time.Time{})
	if len(got) != 1 || got[0].UsedPercent != 10 {
		t.Fatalf("samples = %+v, want the one pre-AL9 reading", got)
	}
}
