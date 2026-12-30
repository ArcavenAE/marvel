//go:build linux

package hostvitals

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadFromFilesAndATolerantPSI(t *testing.T) {
	dir := t.TempDir()
	mi := filepath.Join(dir, "meminfo")
	if err := os.WriteFile(mi, []byte(meminfoSample), 0o600); err != nil {
		t.Fatal(err)
	}

	// No PSI file, as on a kernel built without it: swap still reads and the
	// pressure group stays a gap.
	r := readFrom(mi, filepath.Join(dir, "absent"))
	if !r.SwapOK || r.SwapTotal != 2097152<<10 || r.PSIOK {
		t.Errorf("readFrom with no PSI file = %+v", r)
	}

	psi := filepath.Join(dir, "memory")
	if err := os.WriteFile(psi, []byte("some avg10=2.00 avg60=0 avg300=0 total=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = readFrom(mi, psi)
	if !r.PSIOK || r.PSISomeAvg10 != 2 {
		t.Errorf("readFrom with a PSI file = %+v", r)
	}
}

// Read is the real host. It must not panic, and a Linux host with /proc has
// swap lines in meminfo.
func TestReadOnThisHost(t *testing.T) {
	if _, err := os.Stat("/proc/meminfo"); err != nil {
		t.Skip("no /proc/meminfo")
	}
	if r := Read(); !r.SwapOK {
		t.Errorf("Read() = %+v, want a swap reading from /proc/meminfo", r)
	}
}

func TestReadLoadCPUFromFiles(t *testing.T) {
	dir := t.TempDir()
	la, st := filepath.Join(dir, "loadavg"), filepath.Join(dir, "stat")
	if err := os.WriteFile(la, []byte("0.50 1.25 2.00 1/467 12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st, []byte("cpu  100 20 30 400 50 6 7 8 0 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var r Reading
	readLoadCPU(&r, la, st)
	if !r.LoadOK || r.Load1 != 0.5 || r.Load5 != 1.25 || r.Load15 != 2 {
		t.Errorf("load = %+v, want 0.5 1.25 2", r)
	}
	if !r.CPUOK || r.CPUBusyTicks != 171 || r.CPUTotalTicks != 621 {
		t.Errorf("cpu = %+v, want 171 busy of 621", r)
	}
	var none Reading
	readLoadCPU(&none, filepath.Join(dir, "absent"), filepath.Join(dir, "absent2"))
	if none.LoadOK || none.CPUOK {
		t.Errorf("absent files gave %+v, want both groups left as a gap", none)
	}
}
