package daemon

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/config"
)

// The daemon hands StartCold the cluster's resume-on-boot setting: on with a
// 7-day window when no cluster entry is known, and the entry's own values when
// one is (docs/design/resume-on-boot.md section 2.5).
func TestBootConfigReadsTheClusterSetting(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	got := d.bootConfig()
	if !got.ClusterOn || got.Window != config.DefaultResumeOnBootWindow {
		t.Errorf("no cluster entry: %+v, want on with the default window", got)
	}

	off := false
	d.bootCluster = &config.Cluster{ResumeOnBoot: &off, ResumeOnBootWithin: "36h"}
	got = d.bootConfig()
	if got.ClusterOn || got.Window != 36*time.Hour {
		t.Errorf("cluster off for 36h: %+v, want off with a 36h window", got)
	}
}
