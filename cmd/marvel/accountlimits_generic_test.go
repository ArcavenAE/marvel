package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The senders fill the generic window (I-690 AL9). The fields are read through
// JSON, so these compile on a tree that has not got them.

func windowMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func wantField(t *testing.T, where string, m map[string]any, key string, want any) {
	t.Helper()
	if got := m[key]; got != want {
		t.Errorf("%s: %s = %v, want %v (record %v)", where, key, got, want, m)
	}
}

func rolloutWith(t *testing.T, minutes int) (path string, now time.Time) {
	t.Helper()
	now = time.Now().UTC()
	line := fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"limit_id":"codex","primary":{"used_percent":22.0,"window_minutes":%d,"resets_at":%d}}}}`+"\n",
		now.Add(-time.Minute).Format("2006-01-02T15:04:05.000Z"), minutes, now.Add(48*time.Hour).Unix())
	path = filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, now
}

func codexWindows(t *testing.T, minutes int) []map[string]any {
	t.Helper()
	path, now := rolloutWith(t, minutes)
	raw, _ := json.Marshal(map[string]string{"transcript_path": path})
	got, _ := codexAccountWindows(raw, now)
	var out []map[string]any
	for _, w := range got {
		out = append(out, windowMap(t, w))
	}
	return out
}

// The plan row: a codex fixture with window_minutes 120 stores duration 2h,
// kind rolling, source rollout.
func TestACodexWindowOfOneHundredTwentyMinutesIsTwoHoursRollingFromTheRollout(t *testing.T) {
	t.Parallel()
	ws := codexWindows(t, 120)
	if len(ws) != 1 {
		t.Fatalf("windows = %v, want one", ws)
	}
	wantField(t, "120m", ws[0], "name", "120m")
	wantField(t, "120m", ws[0], "duration", "2h")
	wantField(t, "120m", ws[0], "kind", "rolling")
	wantField(t, "120m", ws[0], "source", "rollout")
}

// The two lengths the fleet sees keep their names and gain a length in the unit
// a reader expects: hours up to a week short of 168h, days from there.
func TestTheCodexDurationReadsInHoursAndDays(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		minutes int
		want    string
	}{
		{300, "5h"},
		{10080, "7d"},
		{1440, "24h"},
		{43200, "30d"},
		{45, "45m"},
		{90, "90m"},       // not a whole hour: stays in minutes
		{10100, "10100m"}, // past a week but not a whole day or hour
		{10140, "169h"},   // past a week, a whole hour, not a whole day
	} {
		ws := codexWindows(t, tc.minutes)
		if len(ws) != 1 {
			t.Fatalf("%d minutes: windows = %v, want one", tc.minutes, ws)
		}
		wantField(t, fmt.Sprintf("%d minutes", tc.minutes), ws[0], "duration", tc.want)
		wantField(t, fmt.Sprintf("%d minutes", tc.minutes), ws[0], "source", "rollout")
	}
}

// A rollout that declares no length gives no duration: an absent length is not
// guessed from the slot. The duration half passes before the change (a control);
// the source half is the red part.
func TestACodexWindowWithNoLengthGetsNoDuration(t *testing.T) {
	t.Parallel()
	ws := codexWindows(t, 0)
	if len(ws) != 1 {
		t.Fatalf("windows = %v, want one", ws)
	}
	if _, ok := ws[0]["duration"]; ok {
		t.Errorf("duration present with no window_minutes: %v", ws[0])
	}
	wantField(t, "no length", ws[0], "source", "rollout")
}

// The plan row: a claude statusline fixture stores source statusline.
func TestAClaudeStatuslineWindowCarriesItsSource(t *testing.T) {
	t.Parallel()
	got := claudeAccountWindows(readTestdata(t, "statusline-2.1.226-rate-limits-synthetic.json"))
	if len(got) != 2 {
		t.Fatalf("windows = %+v, want two", got)
	}
	for _, w := range got {
		wantField(t, w.Name, windowMap(t, w), "source", "statusline")
	}
}

// A gateway's spend limit rides in the same block (Claude Code 2.1.284: used_usd,
// limit_usd, period). The fixture is synthetic, as the other statusline one is.
func TestTheStatuslineSpendLimitIsLiftedAsAWindowInDollars(t *testing.T) {
	t.Parallel()
	got := claudeAccountWindows(readTestdata(t, "statusline-spend-limit-synthetic.json"))
	if len(got) != 1 {
		t.Fatalf("windows = %+v, want the spend_limit window", got)
	}
	m := windowMap(t, got[0])
	wantField(t, "spend_limit", m, "name", "spend_limit")
	wantField(t, "spend_limit", m, "unit", "usd")
	wantField(t, "spend_limit", m, "used", 12.5)
	wantField(t, "spend_limit", m, "limit", 50.0)
	wantField(t, "spend_limit", m, "duration", "month")
	wantField(t, "spend_limit", m, "kind", "fixed")
	wantField(t, "spend_limit", m, "source", "statusline")
	// No percentage is derived from the two figures (director ruling
	// 01M8SN5CPT): a dollar window does not bind, gate or alert.
	if _, ok := m["used_percent"]; ok {
		t.Errorf("spend_limit carries a percentage: %v", m)
	}
}

// A spend limit that is not a reading is left out. This is a control: it passes
// before the change, since nothing lifts a spend_limit yet, and must keep
// passing after it.
func TestASpendLimitThatIsNotAReadingIsLeftOut(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"no used":        `{"rate_limits":{"spend_limit":{"limit_usd":50,"period":"month"}}}`,
		"negative used":  `{"rate_limits":{"spend_limit":{"used_usd":-5,"limit_usd":50,"period":"month"}}}`,
		"null block":     `{"rate_limits":{"spend_limit":null}}`,
		"string figures": `{"rate_limits":{"spend_limit":{"used_usd":"5","limit_usd":"50"}}}`,
	} {
		if got := claudeAccountWindows([]byte(body)); len(got) != 0 {
			t.Errorf("%s: windows = %+v, want none", name, got)
		}
	}
}

// The design allows a window with no limit: the figure is the reading. A limit
// that cannot be one (zero or negative) is treated as absent, not guessed at,
// and the used figure still stands.
func TestASpendLimitWithNoUsableLimitKeepsTheUsedFigureOnly(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"no limit":       `{"rate_limits":{"spend_limit":{"used_usd":5,"period":"month"}}}`,
		"zero limit":     `{"rate_limits":{"spend_limit":{"used_usd":5,"limit_usd":0,"period":"month"}}}`,
		"negative limit": `{"rate_limits":{"spend_limit":{"used_usd":5,"limit_usd":-1,"period":"month"}}}`,
	} {
		got := claudeAccountWindows([]byte(body))
		if len(got) != 1 {
			t.Errorf("%s: windows = %+v, want one", name, got)
			continue
		}
		m := windowMap(t, got[0])
		wantField(t, name, m, "used", 5.0)
		wantField(t, name, m, "unit", "usd")
		for _, k := range []string{"limit", "used_percent"} {
			if _, ok := m[k]; ok {
				t.Errorf("%s: %s present: %v", name, k, m)
			}
		}
	}
}

// A period this build does not know is not carried as a duration, and the
// window is still lifted: the dollars are a reading either way.
func TestAnUnknownSpendPeriodGivesNoDuration(t *testing.T) {
	t.Parallel()
	got := claudeAccountWindows([]byte(`{"rate_limits":{"spend_limit":{"used_usd":5,"limit_usd":50,"period":"fortnight"}}}`))
	if len(got) != 1 {
		t.Fatalf("windows = %+v, want one", got)
	}
	m := windowMap(t, got[0])
	if _, ok := m["duration"]; ok {
		t.Errorf("duration carried for an unknown period: %v", m)
	}
	if _, ok := m["kind"]; ok {
		t.Errorf("kind carried for an unknown period: %v", m)
	}
	wantField(t, "fortnight", m, "unit", "usd")
}

// The five-hour and seven-day windows beside a spend limit are unchanged.
func TestASpendLimitBesideTheTwoWindowsIsLiftedWithThem(t *testing.T) {
	t.Parallel()
	body := `{"rate_limits":{"five_hour":{"used_percentage":41,"resets_at":1786000000},"seven_day":{"used_percentage":63,"resets_at":1786400000},"spend_limit":{"used_usd":1,"limit_usd":4,"period":"month"}}}`
	got := claudeAccountWindows([]byte(body))
	names := map[string]bool{}
	for _, w := range got {
		names[w.Name] = true
	}
	if len(got) != 3 || !names["five_hour"] || !names["seven_day"] || !names["spend_limit"] {
		t.Fatalf("windows = %+v, want five_hour, seven_day and spend_limit", got)
	}
}

// The observation stamp keys on the figure. Two dollar readings that differ
// only in the used figure are two figures, or an old stamp would stand for a
// new reading.
func TestTheFigureOfADollarReadingChangesWithTheUsedFigure(t *testing.T) {
	t.Parallel()
	one := `{"name":"spend_limit","unit":"usd","used":5,"limit":50}`
	two := `{"name":"spend_limit","unit":"usd","used":6,"limit":50}`
	figure := func(text string) string {
		var w api.AccountWindow
		if err := json.Unmarshal([]byte(text), &w); err != nil {
			t.Fatal(err)
		}
		return figureOf([]api.AccountWindow{w})
	}
	if figure(one) == figure(two) {
		t.Fatal("two different used figures fingerprint alike")
	}
}
