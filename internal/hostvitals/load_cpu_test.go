package hostvitals

import (
	"strings"
	"testing"
)

func thresholdNamed(t *testing.T, snap Snapshot, name string) Threshold {
	t.Helper()
	for _, th := range snap.Thresholds {
		if th.Name == name {
			return th
		}
	}
	t.Fatalf("snapshot has no threshold named %q; got %+v", name, snap.Thresholds)
	return Threshold{}
}

// /proc/loadavg carries the three averages first, then runnable/total tasks
// and the last pid, which are not load figures.
func TestParseLoadavgReadsTheThreeAverages(t *testing.T) {
	l1, l5, l15, ok := parseLoadavg("0.52 0.58 1.59 1/467 12345\n")
	if !ok || l1 != 0.52 || l5 != 0.58 || l15 != 1.59 {
		t.Errorf("parseLoadavg = %v %v %v %v, want 0.52 0.58 1.59 true", l1, l5, l15, ok)
	}
}

func TestParseLoadavgRefusesWhatIsNotAReading(t *testing.T) {
	for _, in := range []string{"", "0.52 0.58\n", "a b c 1/2 3\n", "-1 0 0 1/2 3\n", "0.1 NaN 0.3 1/2 3\n"} {
		if _, _, _, ok := parseLoadavg(in); ok {
			t.Errorf("parseLoadavg(%q) ok = true, want false", in)
		}
	}
}

// Busy is every field but idle and iowait: user, nice, system, irq, softirq
// and steal. Guest time is already inside user and nice and is not added twice.
func TestParseProcStatCPUSplitsBusyFromIdle(t *testing.T) {
	in := "cpu  100 20 30 400 50 6 7 8 9 10\ncpu0 1 1 1 1 1 1 1 1 1 1\nintr 5\n"
	busy, total, ok := parseProcStatCPU(in)
	if !ok || busy != 171 || total != 621 {
		t.Errorf("parseProcStatCPU = %d %d %v, want 171 621 true", busy, total, ok)
	}
}

func TestParseProcStatCPURefusesWhatIsNotAReading(t *testing.T) {
	for _, in := range []string{"", "cpu0 1 2 3 4 5 6 7 8\n", "cpu  1 2 3\n", "cpu  a b c d e f g h\n", "intr 5\n"} {
		if _, _, ok := parseProcStatCPU(in); ok {
			t.Errorf("parseProcStatCPU(%q) ok = true, want false", in)
		}
	}
}

func TestSnapshotShowsTheLoadAverages(t *testing.T) {
	s := New(true, func() Reading {
		return Reading{LoadOK: true, Load1: 1.5, Load5: 2.25, Load15: 3}
	}, &recorder{})
	s.Sample()
	th := thresholdNamed(t, s.Snapshot(), "host load")
	if th.State != "none" || th.Line != "no line" {
		t.Errorf("host load = state %q line %q, want none and no line: the design names no line", th.State, th.Line)
	}
	if th.Detail != "1.50 2.25 3.00 (1, 5 and 15 minutes)" {
		t.Errorf("host load detail = %q", th.Detail)
	}
}

func TestSnapshotLoadIsAGapWhenTheHostGivesNone(t *testing.T) {
	s := New(true, func() Reading { return Reading{} }, &recorder{})
	s.Sample()
	th := thresholdNamed(t, s.Snapshot(), "host load")
	if th.State != "gap" || !strings.Contains(th.Detail, "no load average") {
		t.Errorf("host load = %+v, want a gap that says the host gave no load average", th)
	}
}

// CPU is the busy share between two samples, so the first sample has no
// figure and says so rather than showing zero.
func TestSnapshotCPUIsTheBusyShareBetweenTwoSamples(t *testing.T) {
	readings := []Reading{
		{CPUOK: true, CPUBusyTicks: 100, CPUTotalTicks: 400},
		{CPUOK: true, CPUBusyTicks: 160, CPUTotalTicks: 500},
	}
	i := 0
	s := New(true, func() Reading { r := readings[i]; i++; return r }, &recorder{})

	s.Sample()
	th := thresholdNamed(t, s.Snapshot(), "host CPU")
	if th.State != "none" || th.Detail != "first sample" {
		t.Errorf("after one sample host CPU = %+v, want state none, detail first sample", th)
	}
	s.Sample()
	th = thresholdNamed(t, s.Snapshot(), "host CPU")
	if th.State != "none" || th.Line != "no line" || th.Detail != "60% busy since the last sample" {
		t.Errorf("after two samples host CPU = %+v, want 60%% busy and no line", th)
	}
}

// A counter that went backwards (a reboot, a wrapped counter) is not a
// negative share: the sample starts the series again.
func TestSnapshotCPUCounterThatRestartsIsAFirstSample(t *testing.T) {
	readings := []Reading{
		{CPUOK: true, CPUBusyTicks: 900, CPUTotalTicks: 1000},
		{CPUOK: true, CPUBusyTicks: 5, CPUTotalTicks: 10},
	}
	i := 0
	s := New(true, func() Reading { r := readings[i]; i++; return r }, &recorder{})
	s.Sample()
	s.Sample()
	th := thresholdNamed(t, s.Snapshot(), "host CPU")
	if th.Detail != "first sample" {
		t.Errorf("host CPU detail = %q, want first sample after the counter restarted", th.Detail)
	}
}

func TestSnapshotCPUIsAGapWhenTheHostGivesNone(t *testing.T) {
	s := New(true, func() Reading { return Reading{} }, &recorder{})
	s.Sample()
	th := thresholdNamed(t, s.Snapshot(), "host CPU")
	if th.State != "gap" || !strings.Contains(th.Detail, "no CPU") {
		t.Errorf("host CPU = %+v, want a gap that says the host gave no CPU figure", th)
	}
}

// Every figure is diagnostic: a load of a thousand and a fully busy CPU
// refuse nothing, emit nothing and never read over.
func TestLoadAndCPUNeverCrossAnything(t *testing.T) {
	readings := []Reading{
		{LoadOK: true, Load1: 1000, Load5: 1000, Load15: 1000, CPUOK: true, CPUBusyTicks: 0, CPUTotalTicks: 100},
		{LoadOK: true, Load1: 1000, Load5: 1000, Load15: 1000, CPUOK: true, CPUBusyTicks: 100, CPUTotalTicks: 200},
	}
	i := 0
	rec := &recorder{}
	s := New(true, func() Reading { r := readings[i]; i++; return r }, rec)
	s.Sample()
	s.Sample()
	if len(rec.got) != 0 {
		t.Errorf("load and CPU emitted %v, want no event", rec.kinds())
	}
	snap := s.Snapshot()
	for _, name := range []string{"host load", "host CPU"} {
		if th := thresholdNamed(t, snap, name); th.State != "none" {
			t.Errorf("%s state = %q, want none", name, th.State)
		}
	}
}
