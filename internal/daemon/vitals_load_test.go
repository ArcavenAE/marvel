package daemon

import (
	"testing"

	"github.com/arcavenae/marvel/internal/hostvitals"
)

// host.vitals carries the load averages from the sampler's memory, so the
// fan-out view and the single-cluster view both show them with no new read.
func TestHostVitalsCarriesTheLoadAverages(t *testing.T) {
	d := &Daemon{vitals: hostvitals.New(true, func() hostvitals.Reading {
		return hostvitals.Reading{LoadOK: true, Load1: 1.5, Load5: 2.25, Load15: 3}
	}, nil)}
	d.vitals.Sample()

	snap := vitalsSnapshot(t, d.handleHostVitals())

	if !snap.Reading.LoadOK || snap.Reading.Load1 != 1.5 || snap.Reading.Load5 != 2.25 || snap.Reading.Load15 != 3 {
		t.Errorf("reading = %+v, want the sampled load averages", snap.Reading)
	}
	var found bool
	for _, th := range snap.Thresholds {
		if th.Name == "host load" {
			found = true
			if th.State != "none" {
				t.Errorf("host load state = %q, want none", th.State)
			}
		}
	}
	if !found {
		t.Errorf("thresholds %+v have no host load line", snap.Thresholds)
	}
}
