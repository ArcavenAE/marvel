//go:build darwin

package hostvitals

import (
	"encoding/binary"
	"errors"
	"testing"
)

// vm.loadavg returns three uint32 fixed-point averages, padding to 8 bytes,
// then the scale (fscale, 2048 on macOS) as an int64.
func loadavgBytes(a, b, c uint32, scale int64) []byte {
	out := make([]byte, 24)
	binary.NativeEndian.PutUint32(out[0:], a)
	binary.NativeEndian.PutUint32(out[4:], b)
	binary.NativeEndian.PutUint32(out[8:], c)
	binary.NativeEndian.PutUint64(out[16:], uint64(scale))
	return out
}

func TestParseLoadavgStructDividesByTheScale(t *testing.T) {
	l1, l5, l15, ok := parseLoadavgStruct(loadavgBytes(3072, 4608, 6144, 2048))
	if !ok || l1 != 1.5 || l5 != 2.25 || l15 != 3 {
		t.Errorf("parseLoadavgStruct = %v %v %v %v, want 1.5 2.25 3 true", l1, l5, l15, ok)
	}
}

func TestParseLoadavgStructRefusesWhatIsNotAReading(t *testing.T) {
	for name, in := range map[string][]byte{
		"empty":      nil,
		"short":      make([]byte, 23),
		"zero scale": loadavgBytes(1, 2, 3, 0),
	} {
		if _, _, _, ok := parseLoadavgStruct(in); ok {
			t.Errorf("%s: ok = true, want false", name)
		}
	}
}

// Director ruled on I-876 that host CPU is a gap on darwin: the reader fills
// the load averages where vm.loadavg answers and never sets CPUOK.
func TestDarwinReaderSetsLoadAndNeverCPU(t *testing.T) {
	var r Reading
	readLoad(&r, func(name string, _ ...int) ([]byte, error) {
		if name != "vm.loadavg" {
			t.Errorf("sysctl asked for %q, want vm.loadavg", name)
		}
		return loadavgBytes(3072, 4608, 6144, 2048), nil
	})
	if !r.LoadOK || r.Load1 != 1.5 || r.Load5 != 2.25 || r.Load15 != 3 {
		t.Errorf("reading = %+v, want the load averages 1.5 2.25 3", r)
	}
	if r.CPUOK || r.CPUBusyTicks != 0 || r.CPUTotalTicks != 0 {
		t.Errorf("reading = %+v, want no CPU counters on darwin", r)
	}
}

func TestDarwinReaderLeavesLoadAGapWhenTheSysctlFails(t *testing.T) {
	var r Reading
	readLoad(&r, func(string, ...int) ([]byte, error) { return nil, errors.New("no such oid") })
	if r.LoadOK {
		t.Errorf("reading = %+v, want LoadOK false", r)
	}
}
