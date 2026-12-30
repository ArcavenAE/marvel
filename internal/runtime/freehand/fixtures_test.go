// The freehand adapter is not built. These tests hold the captured fixtures to
// what mapping.md says about them, so the parser is written against fixtures
// that are known to say it.
package freehand

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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

// table returns the rows of the mapping.md table under heading, one slice of
// cells per row, without the header and divider rows.
func table(t *testing.T, heading string) [][]string {
	t.Helper()
	b, err := os.ReadFile("mapping.md")
	if err != nil {
		t.Fatalf("mapping.md: %v", err)
	}
	_, rest, found := strings.Cut(string(b), "\n## "+heading+"\n")
	if !found {
		t.Errorf("mapping.md has no %q section", heading)
		return nil
	}
	rest, _, _ = strings.Cut(rest, "\n## ")
	var rows [][]string
	for _, line := range strings.Split(rest, "\n") {
		if !strings.HasPrefix(line, "|") {
			if len(rows) > 0 {
				break
			}
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(strings.ReplaceAll(cells[i], "**", ""))
		}
		rows = append(rows, cells)
	}
	if len(rows) < 3 {
		t.Errorf("mapping.md %q: no table rows", heading)
		return nil
	}
	return rows[2:]
}

var backticked = regexp.MustCompile("`([^`]+)`")

// names returns the backticked words of a cell.
func names(cell string) []string {
	var out []string
	for _, m := range backticked.FindAllStringSubmatch(cell, -1) {
		out = append(out, m[1])
	}
	return out
}

func first(cell string) string {
	if n := names(cell); len(n) > 0 {
		return n[0]
	}
	return ""
}

func exitCode(cell string) (int, bool) {
	if sig, ok := strings.CutPrefix(cell, "killed by signal "); ok {
		n, err := strconv.Atoi(sig)
		return -n, err == nil
	}
	n, err := strconv.Atoi(cell)
	return n, err == nil
}

func streamNames(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "*.stdout.jsonl"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no stream fixtures: %v", err)
	}
	for i, p := range paths {
		paths[i] = strings.TrimSuffix(filepath.Base(p), ".stdout.jsonl")
	}
	return paths
}

// The stream table lists each line type with exactly the fields the fixtures
// carry, and marks a row no fixture produced as read from source.
func TestFreehandStreamTableMatchesFixtures(t *testing.T) {
	seen := map[string]map[string]bool{}
	for _, name := range streamNames(t) {
		b, err := os.ReadFile(filepath.Join("testdata", name+".stdout.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var e map[string]any
			if line == "" || json.Unmarshal([]byte(line), &e) != nil {
				continue
			}
			typ, _ := e["type"].(string)
			if seen[typ] == nil {
				seen[typ] = map[string]bool{}
			}
			for k := range e {
				if k != "type" {
					seen[typ][k] = true
				}
			}
		}
	}
	listed := map[string]bool{}
	for _, row := range table(t, "Stream lines") {
		typ := first(row[0])
		listed[typ] = true
		fields, ok := seen[typ]
		if !ok {
			if !strings.Contains(row[1], "from source") {
				t.Errorf("%s: no fixture has this line and the row does not say it is from source", typ)
			}
			continue
		}
		got := names(row[1])
		slices.Sort(got)
		want := slices.Sorted(maps.Keys(fields))
		if !slices.Equal(got, want) {
			t.Errorf("%s: table lists %v, fixtures carry %v", typ, got, want)
		}
	}
	for typ := range seen {
		if !listed[typ] {
			t.Errorf("%s: in the fixtures and not in the table", typ)
		}
	}
}

// Exit status does not tell a run's outcome on its own, so every case the
// exit table names is held to what was recorded.
func TestFreehandExitTableMatchesFixtures(t *testing.T) {
	got := facts(t)
	listed := map[string]bool{}
	for _, row := range table(t, "Exit status") {
		cases := names(row[0])
		if len(cases) != 1 {
			t.Errorf("exit row %q names no single fixture", row[0])
			continue
		}
		name := cases[0]
		listed[name] = true
		f, ok := got[name]
		if !ok {
			t.Errorf("%s: no recorded facts", name)
			continue
		}
		if exit, ok := exitCode(row[1]); !ok || exit != f.Exit {
			t.Errorf("%s: table exit %q, recorded %d", name, row[1], f.Exit)
		}
		r, _ := result(readEvents(t, name))
		stream, _ := r.Status.(string)
		status := first(row[2])
		if status == "" && row[2] != "no line" {
			t.Errorf("%s: status cell %q", name, row[2])
		}
		if status != f.ResultStatus || status != stream {
			t.Errorf("%s: table status %q, recorded %q, stream %q", name, status, f.ResultStatus, stream)
		}
		meta := first(row[3])
		if meta == "" && !strings.HasPrefix(row[3], "no file") {
			t.Errorf("%s: meta cell %q", name, row[3])
		}
		if meta != f.MetaStatus {
			t.Errorf("%s: table meta status %q, recorded %q", name, meta, f.MetaStatus)
		}
	}
	for _, name := range []string{
		"exit-ok", "usage-resumed", "denial", "context-full", "exit-provider-error",
		"usage-limit", "http-429-then-ok", "http-429-always", "http-429-no-retry",
		"exception", "exception-late", "exit-bad-flag", "exit-sigint", "exit-sigterm",
		"child-sigkill",
	} {
		if !listed[name] {
			t.Errorf("%s: not in the exit table", name)
		}
	}
}

// Only a first run's done and a resumed run's replied are success. The status
// table says so, and names every status that exits without being one.
func TestFreehandStatusTableSaysWhatSucceeds(t *testing.T) {
	got := facts(t)
	listed := map[string]bool{}
	var success []string
	for _, row := range table(t, "Result statuses") {
		status := first(row[0])
		listed[status] = true
		if row[1] == "yes" {
			success = append(success, status)
		} else if row[1] != "no" {
			t.Errorf("%s: success cell %q", status, row[1])
		}
		fixtures := names(row[3])
		if len(fixtures) == 0 {
			if row[3] != "from source" {
				t.Errorf("%s: no fixture named and not marked from source", status)
			}
			continue
		}
		for _, name := range fixtures {
			events := readEvents(t, name)
			r, _ := result(events)
			if r.Status != status {
				t.Errorf("%s: fixture %s reports %v", status, name, r.Status)
			}
			if exit, ok := exitCode(row[2]); !ok || exit != got[name].Exit {
				t.Errorf("%s: table exit %q, %s recorded %d", status, row[2], name, got[name].Exit)
			}
			if row[1] == "yes" && len(events) > 0 && events[0].Resumed != (status == "replied") {
				t.Errorf("%s: fixture %s resumed is %v", status, name, events[0].Resumed)
			}
		}
	}
	slices.Sort(success)
	if want := []string{"done", "replied"}; !slices.Equal(success, want) {
		t.Errorf("success statuses %v, want %v", success, want)
	}
	for _, name := range streamNames(t) {
		if r, ok := result(readEvents(t, name)); ok {
			if s, _ := r.Status.(string); !listed[s] {
				t.Errorf("%s: status %q is not in the status table", name, s)
			}
		}
	}
	for _, s := range []string{"stopped_max_turns", "stopped_max_cost", "stopped_refusal"} {
		if !listed[s] {
			t.Errorf("%s: exits 0 by source and is not in the status table", s)
		}
	}
	b, err := os.ReadFile("mapping.md")
	if err != nil || !strings.Contains(string(b), "A status that is not in this table is not success.") {
		t.Errorf("mapping.md does not say an unknown status is not success: %v", err)
	}
}

// The fixtures name no OS release and no local UTC offset of the machine that
// captured them, including the local time inside a session id.
func TestFreehandFixturesCarryNoHostVersionOrOffset(t *testing.T) {
	bad := map[string]*regexp.Regexp{
		"OS version":            regexp.MustCompile(`macOS (?:[1-9]|0\.[1-9])[0-9.]*`),
		"UTC offset":            regexp.MustCompile(`\d\d:\d\d:\d\d(?:\.\d+)?(?:[+-](?:0[1-9]|1\d):?\d\d)`),
		"local time in session": regexp.MustCompile(`\b\d{8}-(?:[1-9]\d{5}|0[1-9]\d{4}|00[1-9]\d{3}|000[1-9]\d\d|0000[1-9]\d|00000[1-9])-[0-9a-f]{6}\b`),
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
		for what, re := range bad {
			if m := re.Find(b); m != nil {
				t.Errorf("%s carries a %s: %q", path, what, m)
			}
		}
		return nil
	})
	if err != nil || seen == 0 {
		t.Errorf("fixtures read: %d, %v", seen, err)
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

func mapping(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("mapping.md")
	if err != nil {
		t.Fatalf("mapping.md: %v", err)
	}
	return string(b)
}

// numbers returns the groups of the one match of re in mapping.md, as numbers.
func numbers(t *testing.T, re string) []int {
	t.Helper()
	m := regexp.MustCompile(re).FindStringSubmatch(strings.Join(strings.Fields(mapping(t)), " "))
	if m == nil {
		t.Errorf("mapping.md has no sentence matching %q", re)
		return nil
	}
	var out []int
	for _, g := range m[1:] {
		n, err := strconv.Atoi(g)
		if err != nil {
			t.Fatalf("%q: %v", g, err)
		}
		out = append(out, n)
	}
	return out
}

// Every stream that ends with a result is named in its status row.
func TestFreehandStatusTableNamesEveryFixtureWithAResult(t *testing.T) {
	seenIn := map[string][]string{}
	for _, row := range table(t, "Result statuses") {
		seenIn[first(row[0])] = names(row[3])
	}
	for _, name := range streamNames(t) {
		if r, ok := result(readEvents(t, name)); ok {
			if s, _ := r.Status.(string); !slices.Contains(seenIn[s], name) {
				t.Errorf("%s: reports %q and that row does not name it", name, s)
			}
		}
	}
}

// The usage table names the keys of result.usage, and input_tokens is read as
// holding the cached tokens: the level equals the last request's input alone.
func TestFreehandUsageKeysAndCachedInput(t *testing.T) {
	want := map[string]bool{}
	for _, name := range streamNames(t) {
		if r, ok := result(readEvents(t, name)); ok {
			for k := range r.RawUsage {
				want[k] = true
			}
		}
	}
	var got []string
	for _, row := range table(t, "Usage") {
		got = append(got, first(row[0]))
	}
	slices.Sort(got)
	if keys := slices.Sorted(maps.Keys(want)); len(keys) != 7 || !slices.Equal(got, keys) {
		t.Errorf("usage table lists %v, fixtures carry %v", got, keys)
	}

	b, err := os.ReadFile(filepath.Join("testdata", "session", "trace-requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var input, cached int
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e struct {
			Kind  string `json:"kind"`
			Usage struct {
				Input   int `json:"input_tokens"`
				Details struct {
					Cached int `json:"cached_tokens"`
				} `json:"input_tokens_details"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if e.Kind == "response" {
			input, cached = e.Usage.Input, e.Usage.Details.Cached
		}
	}
	m, err := os.ReadFile(filepath.Join("testdata", "session", "state", "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Level int `json:"last_context_tokens"`
	}
	if err := json.Unmarshal(m, &meta); err != nil {
		t.Fatal(err)
	}
	said := numbers(t, "`input_tokens` already includes the cached ones: the last request reports input (\\d+), cached (\\d+), and `last_context_tokens` is (\\d+)")
	if said != nil && !slices.Equal(said, []int{input, cached, meta.Level}) {
		t.Errorf("mapping.md says %v, fixtures carry %v", said, []int{input, cached, meta.Level})
	}
	if input != 1300 || cached != 1000 || meta.Level != input {
		t.Errorf("last request input %d, cached %d, level %d; want 1300, 1000, 1300", input, cached, meta.Level)
	}
}

// The retry and request counts in the HTTP 429 section are the recorded ones.
func TestFreehandRetryAndRequestCounts(t *testing.T) {
	said := numbers(t, `(\d+) retries then `+"`error`"+`, exit 1, (\d+) requests in all`)
	b, err := os.ReadFile(filepath.Join("testdata", "results.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]struct {
		Requests int `json:"requests"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	retries := func(name string) (n int) {
		for _, e := range readEvents(t, name) {
			if e.Type == "retry" {
				n++
			}
		}
		return n
	}
	for name, want := range map[string][2]int{"http-429-always": {5, 6}, "http-429-then-ok": {1, 2}, "http-429-no-retry": {0, 1}} {
		if n := retries(name); n != want[0] || got[name].Requests != want[1] {
			t.Errorf("%s: %d retries and %d requests, want %d and %d", name, n, got[name].Requests, want[0], want[1])
		}
	}
	if said != nil && (said[0] != retries("http-429-always") || said[1] != got["http-429-always"].Requests) {
		t.Errorf("mapping.md says %v", said)
	}
}

// Timestamps in the fixtures, written as seconds, count from midnight on the
// capture date.
func TestFreehandFixtureTimestampsStartAtTheCaptureDate(t *testing.T) {
	m := regexp.MustCompile(`Captured (\d{4}-\d\d-\d\d)`).FindStringSubmatch(mapping(t))
	if m == nil {
		t.Fatal("mapping.md names no capture date")
	}
	day, err := time.Parse(time.DateOnly, m[1])
	if err != nil {
		t.Fatal(err)
	}
	seconds := regexp.MustCompile(`\b(?:1[5-9]|2[0-4])\d{8}\b`)
	seen := 0
	err = filepath.WalkDir("testdata", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if err == nil && d.Name() == "capture" {
				return fs.SkipDir
			}
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, v := range seconds.FindAllString(string(b), -1) {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return err
			}
			seen++
			if since := n - day.Unix(); since < 0 || since >= 3600 {
				t.Errorf("%s: %s is %d s from midnight of %s", path, v, since, m[1])
			}
		}
		return nil
	})
	if err != nil || seen == 0 {
		t.Errorf("timestamps read: %d, %v", seen, err)
	}
}
