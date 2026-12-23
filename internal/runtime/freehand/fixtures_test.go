// The freehand adapter is not built. These tests hold the captured fixtures to
// what mapping.md says about them, so the parser is written against fixtures
// that are known to say it.
package freehand

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// status is a string on a result line and a number on a retry line.
type event struct {
	Type    string           `json:"type"`
	Status  any              `json:"status"`
	Resumed bool             `json:"resumed"`
	Version string           `json:"version"`
	Name    string           `json:"name"`
	Result  string           `json:"result"`
	Usage   map[string]int64 `json:"-"`

	RawUsage map[string]any `json:"usage"`
}

func readEvents(t *testing.T, name string) []event {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".stdout.jsonl"))
	if err != nil {
		t.Errorf("fixture %s: %v", name, err)
		return nil
	}
	var out []event
	for i, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if line == "" {
			continue
		}
		var e event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Errorf("fixture %s line %d is not JSON: %v", name, i+1, err)
			return nil
		}
		e.Usage = map[string]int64{}
		for k, v := range e.RawUsage {
			if n, ok := v.(float64); ok {
				e.Usage[k] = int64(n)
			}
		}
		out = append(out, e)
	}
	return out
}

func result(events []event) (event, bool) {
	i := slices.IndexFunc(events, func(e event) bool { return e.Type == "result" })
	if i < 0 {
		return event{}, false
	}
	return events[i], true
}

type fact struct {
	Exit         int    `json:"exit"`
	ResultStatus string `json:"result_status"`
	MetaStatus   string `json:"meta_status"`
	AuthJSON     bool   `json:"auth_json_in_home"`
	ChildRanOn   bool   `json:"child_ran_to_its_end"`
}

func facts(t *testing.T) map[string]fact {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "results.json"))
	if err != nil {
		t.Errorf("fixture results.json: %v", err)
		return nil
	}
	var out map[string]fact
	if err := json.Unmarshal(b, &out); err != nil {
		t.Errorf("fixture results.json: %v", err)
	}
	return out
}

// Exit status does not tell a run's outcome on its own: several result
// statuses share a code, and three exits carry no result line at all.
func TestFreehandExitAndResultStatus(t *testing.T) {
	got := facts(t)
	for name, want := range map[string]struct {
		exit   int
		status string
	}{
		"exit-ok":             {0, "done"},
		"denial":              {0, "done"},
		"context-full":        {0, "context_full"},
		"exit-provider-error": {1, "error"},
		"usage-limit":         {1, "stopped_usage_limit"},
		"http-429-then-ok":    {0, "done"},
		"http-429-always":     {1, "error"},
		"http-429-no-retry":   {1, "error"},
		"exception":           {1, ""},
		"exception-late":      {1, ""},
		"exit-bad-flag":       {2, ""},
		"exit-sigint":         {130, ""},
		"exit-sigterm":        {-15, ""},
	} {
		f, ok := got[name]
		if !ok {
			t.Errorf("%s: no recorded facts", name)
			continue
		}
		events := readEvents(t, name)
		r, _ := result(events)
		stream, _ := r.Status.(string)
		if f.Exit != want.exit || f.ResultStatus != want.status || stream != want.status {
			t.Errorf("%s: exit %d, recorded status %q, stream status %q; want %d, %q",
				name, f.Exit, f.ResultStatus, stream, want.exit, want.status)
		}
	}
	if s := got["exception-late"].MetaStatus; s != "running" {
		t.Errorf("exception-late: meta status %q, want the run left at running", s)
	}
}

// Every stdout line of a --json run is JSON, and the first names the version.
func TestFreehandStreamsAreJSONFromTheSessionLine(t *testing.T) {
	names, err := filepath.Glob(filepath.Join("testdata", "*.stdout.jsonl"))
	if err != nil || len(names) == 0 {
		t.Fatalf("no stream fixtures: %v", err)
	}
	for _, path := range names {
		name := strings.TrimSuffix(filepath.Base(path), ".stdout.jsonl")
		events := readEvents(t, name)
		if len(events) > 0 && (events[0].Type != "session" || events[0].Version != "0.1.5") {
			t.Errorf("%s: first line is %q version %q, want session 0.1.5", name, events[0].Type, events[0].Version)
		}
	}
}

// The result usage is cumulative across a resume, so it is never a level.
func TestFreehandUsageIsCumulativeAcrossResume(t *testing.T) {
	first, ok1 := result(readEvents(t, "usage-first"))
	second, ok2 := result(readEvents(t, "usage-resumed"))
	if !ok1 || !ok2 {
		t.Fatalf("result lines present: first %v, resumed %v", ok1, ok2)
	}
	// The resumed run made one request of 1300 input and 30 output tokens.
	for key, added := range map[string]int64{"model_calls": 1, "input_tokens": 1300, "cached_tokens": 1000, "output_tokens": 30} {
		if got := second.Usage[key] - first.Usage[key]; got != added || first.Usage[key] == 0 {
			t.Errorf("%s: first %d, resumed %d; want the resumed total to add %d", key, first.Usage[key], second.Usage[key], added)
		}
	}
	if second.Status != "replied" {
		t.Errorf("resumed status %q, want replied", second.Status)
	}
}

func TestFreehandCompactionEvents(t *testing.T) {
	var types []string
	for _, e := range readEvents(t, "compaction") {
		types = append(types, e.Type)
	}
	for _, want := range []string{"compaction_start", "compaction", "result"} {
		if !slices.Contains(types, want) {
			t.Errorf("compaction fixture has no %s line: %v", want, types)
		}
	}
}

// A hook denial reads as a tool result, and a config broken mid-run turns the
// hook off: the same command then runs.
func TestFreehandHookDenialAndBrokenConfig(t *testing.T) {
	ends := func(name string) []string {
		var out []string
		for _, e := range readEvents(t, name) {
			if e.Type == "tool_end" {
				out = append(out, e.Result)
			}
		}
		return out
	}
	const denied = "bash: blocked by hook: fixture deny"
	if got := ends("denial"); len(got) != 1 || got[0] != denied {
		t.Errorf("denial tool_end = %q, want one %q", got, denied)
	}
	got := ends("broken-config")
	if len(got) != 3 || got[0] != denied || !strings.HasPrefix(got[2], "FORBIDDEN\n") {
		t.Errorf("broken-config tool_end = %q, want denied, then the same command running", got)
	}
}

func TestFreehandSignalledChildren(t *testing.T) {
	got := facts(t)
	for name, survives := range map[string]bool{"child-sigint": false, "child-sigterm": true, "child-sigkill": true} {
		f, ok := got[name]
		if !ok || f.ChildRanOn != survives {
			t.Errorf("%s: recorded %v, child ran to its end %v; want %v", name, ok, f.ChildRanOn, survives)
		}
	}
}

// Nothing kept here may carry a key or a person's paths. The capture script is
// left out: it is where the invented key is written.
func TestFreehandFixturesCarryNoKeyOrHomePath(t *testing.T) {
	for name, f := range facts(t) {
		if f.AuthJSON {
			t.Errorf("%s: auth.json was left in the private home", name)
		}
	}
	seen := 0
	err := filepath.WalkDir("testdata", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "capture" {
				return fs.SkipDir
			}
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		seen++
		for _, bad := range []string{"sk-fixture", "/Users/", "/home/", "/private/tmp", "/var/folders"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s contains %q", path, bad)
			}
		}
		return nil
	})
	if err != nil || seen == 0 {
		t.Errorf("fixtures read: %d, %v", seen, err)
	}
}
