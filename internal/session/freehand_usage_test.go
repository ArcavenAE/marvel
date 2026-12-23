package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
)

// The parser a freehand launch gets reads meta.json under that seat's own home,
// so the daemon has to say which home that is.
func TestFreehandLaunchParserReadsItsSeatsMeta(t *testing.T) {
	_, plan := freehandLaunch(t, fakeSecrets{"bedrock": {freehandKey, "delivered-marker"}}, time.Second)
	p := plan("seat-g1-0")
	if p.stream == nil {
		t.Fatal("a headless freehand launch has no stream")
	}
	home := p.env["FREEHAND_HOME"]
	if home == "" {
		t.Fatal("the launch has no FREEHAND_HOME")
	}
	dir := filepath.Join(home, "sessions", "s1")
	if err := os.MkdirAll(filepath.Join(dir, ".state"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, ".state", "meta.json"), `{"model_calls": 1, "last_context_tokens": 1300}`, 0o600)
	line, err := json.Marshal(map[string]string{"type": "session", "id": "s1", "path": dir})
	if err != nil {
		t.Fatal(err)
	}
	var level int
	if err := p.stream.Parser.Parse(context.Background(), strings.NewReader(string(line)+"\n"), func(e rtevents.Event) {
		if d, ok := e.Data.(rtevents.TurnData); ok && d.Request != nil {
			level = d.Request.Level
		}
	}); err != nil {
		t.Fatal(err)
	}
	if level != 1300 {
		t.Errorf("level = %d, want 1300 from the seat's meta.json", level)
	}
}

// A token ceiling is accepted for freehand, which has a usage profile, and not
// for goose, which streams and has none, or for an interactive freehand, which
// has a profile and no stream.
func TestFreehandIsMetered(t *testing.T) {
	mgr, _ := freehandLaunch(t, fakeSecrets{}, time.Second)
	for name, want := range map[string]bool{"freehand": true, "goose": false} {
		r := api.ManifestRole{Name: "seat"}
		r.Runtime.Image, r.Runtime.Mode = name, api.RuntimeModeHeadless
		if got := mgr.CanMeterRole(r); got != want {
			t.Errorf("%s: CanMeterRole = %v, want %v", name, got, want)
		}
	}
	r := api.ManifestRole{Name: "seat"}
	r.Runtime.Image = "freehand"
	if mgr.CanMeterRole(r) {
		t.Error("an interactive freehand role publishes no stream, so it is not metered")
	}
}
