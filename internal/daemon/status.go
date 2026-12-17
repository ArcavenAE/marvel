package daemon

import (
	"log"
	"net"
	"slices"
	"time"

	"github.com/arcavenae/marvel/internal/bus"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/timing"
)

// MRVLState is how far the mrvl:// listener reaches, read from the address the
// daemon actually bound and never from flag text or client config.
type MRVLState string

const (
	// MRVLOff means no mrvl:// listener: the unix socket only.
	MRVLOff MRVLState = "off"
	// MRVLLoopback means the listener is bound to a loopback address.
	MRVLLoopback MRVLState = "loopback"
	// MRVLNetwork means any other bind, and a wildcard bind counts.
	MRVLNetwork MRVLState = "network"
)

// MRVLStatus is the mrvl:// half of the daemon status.
type MRVLStatus struct {
	State MRVLState `json:"state"`
	// Addr is the bound address, host:port, empty when the listener is off.
	Addr string `json:"addr,omitempty"`
}

// DaemonStatus is the answer to daemon.status: who this daemon is and what it
// is reachable through. It describes the daemon that answered, not a session
// (docs/design/get-sessions-output.md section 2). Diagnostic only.
type DaemonStatus struct {
	// Home is the layout home the daemon is rooted at.
	Home string `json:"home,omitempty"`
	// Cluster is the name the daemon's own config gives the cluster it
	// serves, empty when the config names none.
	Cluster string `json:"cluster,omitempty"`
	// MRVL is the mrvl:// listener.
	MRVL MRVLStatus `json:"mrvl"`
	// TmuxSocket is the tmux server name the daemon's driver uses, the value
	// of `tmux -L`. The daemon derives it from its own HOME or from
	// MARVEL_TMUX_SOCKET, so a client that does not share that environment, a
	// remote one included, cannot compute it. Absent when the daemon has no
	// driver, and from a daemon older than this field.
	TmuxSocket string `json:"tmux_socket,omitempty"`
	// Watcher is the watcher's mode, off or report (docs/design/
	// watcher-mail-age-first-slice.md, 2.3). Absent from a daemon older than
	// this field.
	Watcher string `json:"watcher,omitempty"`
	// Bus is the same value bus.status returns, absent when the cluster has
	// no bus.
	Bus *bus.Status `json:"bus,omitempty"`
	// AdoptingSince is when the daemon began serving ahead of start-time
	// adoption. Present only while adoption is still running.
	AdoptingSince *time.Time `json:"adopting_since,omitempty"`
	// Timings is each timed site's histogram, its budget and its overrun count,
	// plus the missed-tick counter (I-451). Absent from a daemon older than this
	// field.
	Timings *timing.Report `json:"timings,omitempty"`
	// Refusals counts the seats now refused for presenting no token, by cause
	// (token-file-missing, token-dir-missing, token-file-replaced): a gauge,
	// which falls when a seat's next beat is accepted. A token-file-present
	// refusal is not in it, because it leaves the seat's record alone (the
	// sender is most often an orphan beside a live seat). The gauge counts
	// every seat that counts as alive, pending and crashloop-backoff included,
	// while the HEALTH suffix and the REFUSED line of the sessions view count
	// running seats only. RefusalsTotal counts the refusals themselves by
	// cause since this daemon started, throttled notices included, and is the
	// only place a token-file-present refusal is counted besides the orphan
	// sighting. Both are diagnostic only.
	Refusals      map[string]int `json:"refusals,omitempty"`
	RefusalsTotal map[string]int `json:"refusals_total,omitempty"`
	// SecretRepairs counts the secret files this daemon has restored since it
	// started, by the cause that needed the repair (missing, hash-changed,
	// fingerprint-changed).
	SecretRepairs map[string]int `json:"secret_repairs,omitempty"`
}

// classifyBind maps a bound address to its reach.
func classifyBind(addr net.Addr) MRVLState {
	if addr == nil {
		return MRVLOff
	}
	var ip net.IP
	switch a := addr.(type) {
	case *net.TCPAddr:
		ip = a.IP
	default:
		host, _, err := net.SplitHostPort(addr.String())
		if err != nil {
			return MRVLNetwork
		}
		ip = net.ParseIP(host)
	}
	// A bind that names no host, or one this code cannot read, is not
	// shown as local: the safe wrong answer is network.
	if ip == nil || ip.IsUnspecified() || !ip.IsLoopback() {
		return MRVLNetwork
	}
	return MRVLLoopback
}

// identifyCluster records the name the daemon's config gives the cluster
// that listens on socketPath.
func (d *Daemon) identifyCluster(socketPath string) {
	cfg, err := config.Load()
	if err != nil || cfg == nil {
		return
	}
	first := cfg.ClusterForSocket(socketPath)
	if first == nil {
		return
	}
	// ClusterForSocket returns the first entry that matches. When a second
	// one also matches (two entries on one path, or a socketless entry beside
	// an alias at the default), the daemon cannot tell which one a client
	// came in through, so it reports no name and a client sees no mismatch it
	// did not cause. The same function is shared with the schedule cap and the
	// services attach, so the check is made here, by asking again without the
	// first match.
	rest := &config.Config{Clusters: slices.DeleteFunc(slices.Clone(cfg.Clusters), func(c config.Cluster) bool {
		return c.Name == first.Name
	})}
	if other := rest.ClusterForSocket(socketPath); other != nil {
		log.Printf("cluster identity: entries %q and %q both name %s; reporting no cluster name", first.Name, other.Name, socketPath)
		return
	}
	d.cluster = first.Name
}

// handleDaemonStatus answers daemon.status.
func (d *Daemon) handleDaemonStatus() daemonrpc.Response {
	st := DaemonStatus{Home: d.home, Cluster: d.cluster, MRVL: MRVLStatus{State: MRVLOff}}
	if srv := d.sshServer.Load(); srv != nil {
		if addr := srv.Addr(); addr != nil {
			st.MRVL = MRVLStatus{State: classifyBind(addr), Addr: addr.String()}
		}
	}
	st.TmuxSocket = d.driver.Socket()
	st.Watcher = d.watchMode
	if d.timing != nil {
		rep := d.timing.Report()
		st.Timings = &rep
	}
	if b, ok := d.busStatus(); ok {
		st.Bus = &b
	}
	st.Refusals = d.refusedSeatsByCause()
	st.RefusalsTotal = d.refusalTotalsSnapshot()
	if d.sessMgr != nil {
		st.SecretRepairs = d.sessMgr.SecretRepairTotals()
	}
	if ns := d.adoptingSince.Load(); ns != 0 {
		since := time.Unix(0, ns).UTC()
		st.AdoptingSince = &since
	}
	return respond(st)
}
