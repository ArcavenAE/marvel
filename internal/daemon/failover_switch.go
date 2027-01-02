package daemon

import (
	"log"

	"github.com/arcavenae/marvel/internal/config"
)

// loadFailoverMoves sets up the executor of account failover moves. The switch
// is the one of the cluster entry whose socket is ours; off, or a config that
// cannot be read, starts no move. The executor is set up either way, so a move
// a stopped daemon left is still ended.
func (d *Daemon) loadFailoverMoves(socketPath string) {
	on := false
	if cfg, err := config.Load(); configLoadUsable(err) && cfg != nil {
		on = cfg.ClusterForSocket(socketPath).FailoverMovesOn()
	}
	dir := ""
	if d.failoverEval != nil {
		dir = d.failoverEval.dir
	}
	d.failoverRun = &failoverRunner{store: d.store, teams: d.teamCtrl, events: d.events, on: on, dir: dir}
	if on {
		log.Printf("failover moves: on")
	}
}
