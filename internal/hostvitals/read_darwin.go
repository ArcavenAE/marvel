//go:build darwin

package hostvitals

import (
	"encoding/binary"

	"golang.org/x/sys/unix"
)

// Read takes one reading of this host by sysctl in the daemon's own process.
// Nothing is exec'd: the figures are the ones `sysctl vm.swapusage` and
// `memory_pressure` print.
func Read() Reading {
	r := readWith(unix.SysctlRaw, unix.SysctlUint32)
	readExtras(&r, unix.SysctlRaw)
	readLoad(&r, unix.SysctlRaw)
	return r
}

// readExtras adds physical memory (hw.memsize) and the compressor swapper's
// cumulative swap-in count (vm.compressor.swapper.swapins_total). A sysctl the
// host does not answer leaves its field zero.
func readExtras(r *Reading, raw func(string, ...int) ([]byte, error)) {
	if b, err := raw("hw.memsize"); err == nil {
		if v, ok := nativeUint(b); ok {
			r.MemTotal = v
		}
	}
	if b, err := raw("vm.compressor.swapper.swapins_total"); err == nil {
		if v, ok := nativeUint(b); ok {
			r.SwapIns, r.SwapInsOK = v, true
		}
	}
}

// nativeUint reads a 4 or 8 byte native-endian unsigned integer.
func nativeUint(b []byte) (uint64, bool) {
	switch len(b) {
	case 4:
		return uint64(binary.NativeEndian.Uint32(b)), true
	case 8:
		return binary.NativeEndian.Uint64(b), true
	}
	return 0, false
}

// readWith is Read with the two sysctl calls passed in, so a test can feed it.
func readWith(raw func(string, ...int) ([]byte, error), u32 func(string) (uint32, error)) Reading {
	var r Reading
	if b, err := raw("vm.swapusage"); err == nil {
		r.SwapUsed, r.SwapTotal, r.SwapOK = parseSwapUsage(b)
	}
	lvl, errL := u32("kern.memorystatus_vm_pressure_level")
	free, errF := u32("kern.memorystatus_level")
	if errL == nil && errF == nil && free <= 100 {
		r.KernelPressureOK = true
		r.PressureLevel = int(lvl)
		r.MemoryFreePct = int(free)
	}
	return r
}

// parseSwapUsage reads the xsw_usage struct that vm.swapusage returns: total,
// available and used as three native-endian uint64, then a page size.
func parseSwapUsage(b []byte) (used, total uint64, ok bool) {
	if len(b) < 24 {
		return 0, 0, false
	}
	total = binary.NativeEndian.Uint64(b[0:8])
	used = binary.NativeEndian.Uint64(b[16:24])
	if used > total {
		return 0, 0, false
	}
	return used, total, true
}

// parseLoadavgStruct reads the loadavg struct that vm.loadavg returns: three
// native-endian uint32 fixed-point averages, padding to 8 bytes, then the
// scale (fscale) as an int64. A short buffer or a scale of zero is no reading.
func parseLoadavgStruct(b []byte) (l1, l5, l15 float64, ok bool) {
	if len(b) < 24 {
		return 0, 0, 0, false
	}
	scale := int64(binary.NativeEndian.Uint64(b[16:24]))
	if scale <= 0 {
		return 0, 0, 0, false
	}
	f := float64(scale)
	return float64(binary.NativeEndian.Uint32(b[0:4])) / f,
		float64(binary.NativeEndian.Uint32(b[4:8])) / f,
		float64(binary.NativeEndian.Uint32(b[8:12])) / f, true
}

// readLoad adds the load averages from vm.loadavg. It never sets the CPU
// counters: macOS has no sysctl for them, and the build carries no cgo or mach
// binding to read host_statistics, so host CPU is a gap on darwin (director
// ruling on I-876, option b).
func readLoad(r *Reading, raw func(string, ...int) ([]byte, error)) {
	if b, err := raw("vm.loadavg"); err == nil {
		r.Load1, r.Load5, r.Load15, r.LoadOK = parseLoadavgStruct(b)
	}
}
