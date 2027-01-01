package bus

// A link that is down because no known address of the hub answers cannot be
// healed from here, and a person has to be told so: once when it starts, in
// bus status while it lasts, and once when it ends.

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/arcavenae/marvel/internal/events"
)

// noteHubPath takes one recovery round: hosts were probed and unresolved names
// were not. With nothing proven and the link still down there is no path.
func (s *Supervisor) noteHubPath(hosts, unresolved []string, found hubProbe) {
	var line string
	if len(found.proven) == 0 {
		line = s.noPathText(hosts, unresolved, found)
	}
	s.mu.Lock()
	first := false
	// hubDown is zero once a reading found the link up.
	if !s.hubStopped && s.hubDown > 0 {
		s.noPath = line
		if line != "" && !s.noPathSaid {
			s.noPathSaid, first = true, true
		}
	}
	s.mu.Unlock()
	if first {
		s.emit(events.KindBusHubNoPath, events.SeverityWarning, line)
	}
}

// noPathText says what was tried, why each failed, and what would fix it.
func (s *Supervisor) noPathText(hosts, unresolved []string, found hubProbe) string {
	tried := slices.Clone(unresolved)
	tunnelled := false
	for _, host := range hosts {
		if key, ok := found.shown[host]; ok {
			tried = append(tried, fmt.Sprintf("%s (answered with another host key, %s)", host, key))
			continue
		}
		why := dialReason(found.failed[host])
		if name := s.hubTunnel(host); name != "" {
			why += ", route uses VPN tunnel " + name
			tunnelled = true
		}
		tried = append(tried, fmt.Sprintf("%s (%s)", host, why))
	}
	if len(tried) == 0 {
		tried = []string{"nothing: no address of the hub is known"}
	}
	fix := "put this computer on the same network as the hub"
	if tunnelled {
		fix += ", or have the VPN's owner allow local network traffic"
	}
	return fmt.Sprintf("no path to the hub from this network: tried %s; to fix, %s; marvel keeps trying and reconnects by itself", strings.Join(tried, ", "), fix)
}

func dialReason(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return "no route"
	case errors.As(err, &ne) && ne.Timeout():
		return "timed out"
	default:
		return "no SSH answer"
	}
}

// tunnelNames are the interface name prefixes of VPN tunnels.
var tunnelNames = []string{"utun", "tun", "wg", "ppp", "ipsec", "tailscale"}

// routeTunnel names the tunnel interface the route to host leaves by, or "". A
// UDP connect picks the route and sends nothing.
func routeTunnel(host string, port int) string {
	hostport := net.JoinHostPort(host, strconv.Itoa(port))
	if checkDial(hostport) != nil {
		return ""
	}
	conn, err := net.Dial("udp", hostport)
	if err != nil {
		return ""
	}
	defer func() { _ = conn.Close() }()
	local, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		return ""
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, i := range ifaces {
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.Equal(local.IP) {
				if slices.ContainsFunc(tunnelNames, func(p string) bool { return strings.HasPrefix(i.Name, p) }) {
					return i.Name
				}
				return ""
			}
		}
	}
	return ""
}
