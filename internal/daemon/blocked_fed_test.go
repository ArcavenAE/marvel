package daemon

import (
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/panestate"
)

// withPattern adds a parked pattern for claude at one version to the rig.
func (r *wdRig) withPattern(version, yaml string) {
	r.t.Helper()
	yaml = strings.Replace(yaml, "harness_version: 2.1.283", "harness_version: "+version, 1)
	sets, err := panestate.Load(fstest.MapFS{"claude/" + version + "/p.yaml": {Data: []byte(yaml)}}, ".")
	if err != nil {
		r.t.Fatal(err)
	}
	r.w.sets = append(r.w.sets, sets...)
}

// fullRig covers both the trust and the permission dialog of one version.
func fullRig(t *testing.T) *wdRig {
	t.Helper()
	r := parkedRig(t)
	r.withPattern("2.1.283", blPermissionYAML)
	return r
}

// "-" may be shown only after a look that could have seen a dialog.
func TestTheScreenIsFedOnlyWhenTrustAndPermissionAreCovered(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml []string
		fed  bool
	}{
		"trust only":      {[]string{wdParkedYAML}, false},
		"permission only": {[]string{blPermissionYAML}, false},
		"both":            {[]string{wdParkedYAML, blPermissionYAML}, true},
		"two other dialogs": {[]string{
			strings.Replace(wdParkedYAML, "reason: trust", "reason: update", 1),
			strings.Replace(blPermissionYAML, "reason: permission", "reason: other", 1),
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWDRig(t)
			for _, y := range tc.yaml {
				r.withPattern("2.1.283", y)
			}
			p := r.seat("a", "claude", "2.1.283", 11*time.Minute, 0)
			p.screen = "> \n"
			r.w.Once()
			if p.caps != 1 {
				t.Fatalf("captures = %d, want the screen read once", p.caps)
			}
			if r.screenFed() != tc.fed {
				t.Fatalf("fed = %v, want %v", r.screenFed(), tc.fed)
			}
		})
	}
}

func TestCoverageOfAnotherVersionDoesNotFeed(t *testing.T) {
	r := newWDRig(t)
	r.withPattern("2.1.284", wdParkedYAML)
	r.withPattern("2.1.284", blPermissionYAML)
	p := r.seat("a", "claude", "2.1.283", 11*time.Minute, 0)
	p.screen = "> \n"
	r.w.Once()
	if r.screenFed() {
		t.Fatal("fed by patterns that cover another version")
	}
}

// A dialog that is seen is shown, whatever else is covered.
func TestASeenDialogIsShownOnAPartlyCoveredVersion(t *testing.T) {
	r, _ := trustSeat(t)
	if c := r.causes(); len(c) != 1 || c[0].Kind != api.BlockedDialog || r.screenFed() {
		t.Fatalf("causes = %+v, fed = %v, want the cause on a screen that is not fed", c, r.screenFed())
	}
}
