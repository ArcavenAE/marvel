//go:build darwin

package procstat

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// ps is the only darwin source for CPU and RSS (kinfo_proc carries neither, and
// proc_pidinfo needs cgo). Where ps cannot start, the read says so with
// ErrUnsupported, so callers report CPU and RSS as unavailable, never as zero.
func TestReadWithNoPsOnPathIsUnsupported(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := readProcesses(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("readProcesses with no ps = %v, want ErrUnsupported", err)
	}
	if _, _, err := readProcessesWide(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("readProcessesWide with no ps = %v, want ErrUnsupported", err)
	}
}

func TestReadWithAPsThatMayNotRunIsUnsupported(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if _, err := readProcesses(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("readProcesses with a ps that is not executable = %v, want ErrUnsupported", err)
	}
}

// A ps that starts and fails is a real failure, not an absence.
func TestReadWithAPsThatExitsNonzeroIsAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	_, err := readProcesses()
	if err == nil {
		t.Fatal("readProcesses with a failing ps returned no error")
	}
	if errors.Is(err, ErrUnsupported) {
		t.Errorf("readProcesses with a failing ps = %v, want an error that is not ErrUnsupported", err)
	}
}

func TestSamplerWithNoPsReportsUnsupported(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := NewSampler().Sample([]int{os.Getpid()}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Sample with no ps = %v, want ErrUnsupported", err)
	}
}
