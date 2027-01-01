package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

func TestBlockedCell(t *testing.T) {
	dialog := api.BlockedCause{Kind: api.BlockedDialog, Source: api.BlockedFromScreen, Reason: "trust"}
	denied := api.BlockedCause{Kind: api.BlockedRefusal, Source: api.BlockedFromSessionRecord, Reason: "none"}
	fed := []api.BlockedSource{api.BlockedFromScreen}
	for _, tc := range []struct {
		name string
		rec  *api.Blocked
		want string
	}{
		{"nothing measurable", nil, "n/m"},
		{"measurable and clear", &api.Blocked{Fed: fed}, "-"},
		{"one cause", &api.Blocked{Fed: fed, Causes: []api.BlockedCause{dialog}}, "dialog:trust"},
		{"two causes", &api.Blocked{Fed: fed, Causes: []api.BlockedCause{denied, dialog}}, "dialog:trust +1"},
	} {
		if got := blockedCell(api.Session{Blocked: tc.rec}); got != tc.want {
			t.Errorf("%s: cell = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTheDefaultTableHasTheBlockedColumn(t *testing.T) {
	out := renderSessionTable([]api.Session{{Name: "a", Blocked: &api.Blocked{
		Causes: []api.BlockedCause{{Kind: api.BlockedDialog, Source: api.BlockedFromScreen, Reason: "trust"}},
	}}})
	if !strings.Contains(out, "BLOCKED") || !strings.Contains(out, "dialog:trust") {
		t.Errorf("default table has no BLOCKED cell:\n%s", out)
	}
}

func TestDescribeListsEachBlockedSource(t *testing.T) {
	in, err := json.Marshal(api.Session{Name: "a", Blocked: &api.Blocked{Fed: []api.BlockedSource{api.BlockedFromScreen}}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := withBlockedSources(in)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Sources map[string]string `json:"blocked_sources"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"screen": "fed", "stream": "not measurable", "session-record": "not measurable"}
	for k, v := range want {
		if got.Sources[k] != v {
			t.Errorf("blocked_sources[%s] = %q, want %q (%v)", k, got.Sources[k], v, got.Sources)
		}
	}
}
