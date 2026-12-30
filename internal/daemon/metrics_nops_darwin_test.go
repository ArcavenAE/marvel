//go:build darwin

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/procstat"
)

func metricsSession(name string) *api.Session {
	return &api.Session{
		Name: name, Workspace: "metrics-nops", Team: "squad", Role: "worker",
		Runtime: api.Runtime{Name: "sleep", Command: "sleep"}, State: api.SessionRunning, PID: os.Getpid(),
	}
}

// With no ps to run, CPU and RSS cannot be read on darwin (the kernel table
// carries neither), so the pass publishes nothing: the session stays
// unmeasured and renders "-", and is never stored as zero.
func TestMetricsPassWithNoPsLeavesTheSessionUnmeasured(t *testing.T) {
	skipIfNoTmux(t)
	d, err := New()
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	s := metricsSession("agent-0")
	if err := d.store.CreateSession(s); err != nil {
		t.Fatal(err)
	}
	// After New, which looks up tmux: the pass itself needs no tool but ps.
	t.Setenv("PATH", t.TempDir())
	d.SampleMetricsOnce(procstat.NewSampler())
	wantUnmeasured(t, d, s.Key())
}

// With a ps that runs, the reading is taken as before.
func TestMetricsPassWithAWorkingPsPublishesCPUAndRSS(t *testing.T) {
	skipIfNoTmux(t)
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\necho '  %d     1   2.5      4096'\n", os.Getpid())
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	d, err := New()
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	s := metricsSession("agent-1")
	if err := d.store.CreateSession(s); err != nil {
		t.Fatal(err)
	}
	d.SampleMetricsOnce(procstat.NewSampler())
	got, err := d.store.GetSession(s.Key())
	if err != nil {
		t.Fatal(err)
	}
	if got.MetricsAt.IsZero() {
		t.Fatal("a working ps gave no reading")
	}
	if got.RSSBytes != 4096*1024 || got.CPUPercent != 2.5 {
		t.Errorf("got %.1f%% CPU and %d bytes, want 2.5%% and %d", got.CPUPercent, got.RSSBytes, 4096*1024)
	}
}
