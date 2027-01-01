package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"

	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// hubKeyMu makes a change to the file and to the running bus one step.
var hubKeyMu sync.Mutex

// handleBusHubKey reads, sets or clears the approved hub fingerprint. A change
// is saved to the config file and applied to the running bus.
func (d *Daemon) handleBusHubKey(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.BusHubKeyParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bus.hubkey: %v", err)}
	}
	if d.bus == nil {
		return daemonrpc.Response{Error: "no managed bus is configured for this cluster, so there is no hub key to hold"}
	}
	if d.bus.Bus().HubURL == "" {
		return daemonrpc.Response{Error: "this daemon's config, read once at start, declares no hub (bus.hub.url); " +
			"if the file declares one now, run `marvel daemon reexec` first"}
	}
	hubKeyMu.Lock()
	defer hubKeyMu.Unlock()
	switch p.Action {
	case "get":
	case "set":
		if !config.WholeFingerprint(p.Fingerprint) {
			return daemonrpc.Response{Error: fmt.Sprintf("%q is not a whole SHA256 fingerprint, as marvel keys host-fingerprint prints it", p.Fingerprint)}
		}
		if err := d.changeHubKey(p.Fingerprint, p.Replace); err != nil {
			return daemonrpc.Response{Error: err.Error()}
		}
	case "unset":
		if err := d.changeHubKey("", ""); err != nil {
			return daemonrpc.Response{Error: err.Error()}
		}
	default:
		return daemonrpc.Response{Error: fmt.Sprintf("bus.hubkey: unknown action %q (want get, set or unset)", p.Action)}
	}
	return respond(daemonrpc.BusHubKey{Fingerprint: d.bus.HubKey()})
}

// changeHubKey saves fp as hub.host_key of this daemon's cluster and applies
// it, "" clearing it. A value already there is overwritten by another only
// when replace names it.
func (d *Daemon) changeHubKey(fp, replace string) error {
	running := d.bus.HubKey()
	err := config.Update(func(cfg *config.Config, loadErr error) error {
		if loadErr != nil {
			return loadErr
		}
		cl := cfg.ClusterForSocket(d.sessMgr.SocketPath)
		if cl == nil || cl.Bus == nil || cl.Bus.Hub == nil {
			return errors.New("the config file no longer declares a hub for this daemon's cluster")
		}
		current := cl.Bus.Hub.HostKey
		if current == "" {
			current = running
		}
		if fp != "" && current != "" && current != fp && replace != current {
			return fmt.Errorf("a different hub key is set, %s; to change it pass --replace with that value", current)
		}
		cl.Bus.Hub.HostKey = fp
		return nil
	})
	if err != nil {
		return err
	}
	if err := d.bus.SetHubKey(fp); err != nil {
		return fmt.Errorf("the hub key is saved and in use, but the broker has not taken the change yet (%w); marvel keeps trying, and the same command tries again", err)
	}
	log.Printf("bus: hub.host_key changed from %q to %q", running, fp)
	return nil
}
