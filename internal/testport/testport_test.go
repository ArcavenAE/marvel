package testport_test

import (
	"net"
	"strconv"
	"testing"

	"github.com/arcavenae/marvel/internal/testport"
)

// repeating is a kernel that hands out the port it gave last whenever that port
// can be bound again, so a released port comes straight back. A real kernel does
// this only by chance.
func repeating() testport.Listen {
	last := ""
	return func() (net.Listener, error) {
		if last != "" {
			if l, err := net.Listen("tcp", last); err == nil {
				return l, nil
			}
		}
		l, err := testport.Loopback()
		if err == nil {
			last = l.Addr().String()
		}
		return l, err
	}
}

func portOf(t *testing.T, listen testport.Listen) int {
	t.Helper()
	l, err := listen()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func TestTakeNeverGivesOnePortTwiceWhenTheKernelRepeats(t *testing.T) {
	control := repeating()
	if a, b := portOf(t, control), portOf(t, control); a != b {
		t.Fatalf("control: the allocator gave %d then %d, want a released port again", a, b)
	}

	ports, err := testport.Take(repeating(), 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]bool{}
	for _, p := range ports {
		if seen[p] {
			t.Fatalf("Take gave port %d twice in %v; one server told to listen on it twice cannot start", p, ports)
		}
		seen[p] = true
	}
}

// A server that derives a second port from one it is given (a broker's monitor)
// must not be handed that second port too.
func TestTakeNeverGivesAPortAnotherOneDerives(t *testing.T) {
	const offset = 4000
	// Chosen below the kernel's ephemeral range, so the pair fits under 65535
	// whatever ports the kernel is handing out.
	canBind := func(port int) bool {
		l, err := net.Listen("tcp", addr(port))
		if err == nil {
			_ = l.Close()
		}
		return err == nil
	}
	base := 0
	for p := 30000; p < 31000 && base == 0; p++ {
		if canBind(p) && canBind(p+offset) && canBind(p+2*offset) {
			base = p
		}
	}
	if base == 0 {
		t.Fatal("no free ports an offset apart between 30000 and 31000")
	}
	for _, order := range [][]int{{base, base + offset}, {base + offset, base}} {
		takesNoDerivedPort(t, order, offset)
	}
}

// takesNoDerivedPort offers Take the ports of script first, in that order.
func takesNoDerivedPort(t *testing.T, offered []int, offset int) {
	t.Helper()
	script := []string{addr(offered[0]), addr(offered[1])}
	listen := func() (net.Listener, error) {
		if len(script) == 0 {
			return testport.Loopback()
		}
		next := script[0]
		script = script[1:]
		return net.Listen("tcp", next)
	}

	ports, err := testport.Take(listen, 2, offset)
	if err != nil {
		t.Fatal(err)
	}
	if ports[1] == ports[0]+offset || ports[0] == ports[1]+offset {
		t.Errorf("Take gave %v: one is the port the other one's server derives at +%d", ports, offset)
	}
}

func addr(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }
