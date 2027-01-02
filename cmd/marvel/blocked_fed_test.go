package main

import (
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A clean session record says nothing of a dialog, so "-" takes a fed screen.
func TestTheBlockedCellShowsADashOnlyWhenTheScreenIsFed(t *testing.T) {
	for name, tc := range map[string]struct {
		fed  []api.BlockedSource
		want string
	}{
		"the record only":       {[]api.BlockedSource{api.BlockedFromSessionRecord}, "n/m"},
		"the screen":            {[]api.BlockedSource{api.BlockedFromScreen}, "-"},
		"the screen and record": {[]api.BlockedSource{api.BlockedFromScreen, api.BlockedFromSessionRecord}, "-"},
	} {
		s := api.Session{Blocked: &api.Blocked{Fed: tc.fed}}
		if got := blockedCell(s); got != tc.want {
			t.Errorf("%s: cell = %q, want %q", name, got, tc.want)
		}
	}
}
