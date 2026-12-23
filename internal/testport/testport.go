// Package testport picks loopback ports for a test that starts a server of its
// own. It is for tests only.
package testport

import (
	"fmt"
	"net"
	"slices"
)

// Listen opens a listener on a loopback port that the other side picks.
type Listen func() (net.Listener, error)

// Loopback asks the kernel for a free loopback port.
func Loopback() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }

// Take returns n distinct ports from listen, holding each listener until all n
// are taken, so none can be handed out twice. A non-zero offset is the distance
// from a port to the second port its server derives from it, such as a broker's
// monitor: that port must be free too, and is never one of the n.
//
// The ports are released on return. Another process can still take one before
// the server binds it.
func Take(listen Listen, n, offset int) ([]int, error) {
	const tries = 8192
	var ports []int
	var held []net.Listener
	defer func() {
		for _, l := range held {
			_ = l.Close()
		}
	}()
	for i := 0; i < tries && len(ports) < n; i++ {
		l, err := listen()
		if err != nil {
			return nil, err
		}
		port := l.Addr().(*net.TCPAddr).Port
		// A port whose own derived port is already held fails free below.
		if offset != 0 && (port > 65535-offset || slices.Contains(ports, port-offset) || !free(port+offset)) {
			_ = l.Close()
			continue
		}
		held = append(held, l)
		ports = append(ports, port)
	}
	if len(ports) < n {
		return nil, fmt.Errorf("testport: %d of %d ports after %d tries", len(ports), n, tries)
	}
	return ports, nil
}

// free reports whether a loopback port can be bound right now.
func free(port int) bool {
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}
