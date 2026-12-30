package daemon

import (
	"log"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
)

// loadUnknownKeys reads the cluster's team_file_unknown_keys setting. Anything
// but "refuse" reports, which is the default.
func (d *Daemon) loadUnknownKeys(socketPath string) {
	mode := ""
	if cfg, err := config.Load(); configLoadUsable(err) && cfg != nil {
		if c := cfg.ClusterForSocket(socketPath); c != nil {
			mode = c.TeamFileUnknownKeys
		}
	}
	if mode != "" && mode != "report" && mode != "refuse" {
		log.Printf("config: team_file_unknown_keys %q is not report or refuse; reporting", mode)
	}
	d.refuseUnknownKeys = mode == "refuse"
}

// unknownKeyNotes are the apply warnings for keys reported and keys replaced.
func unknownKeyNotes(m *api.Manifest) []string {
	var out []string
	for _, k := range m.UnknownKeys() {
		out = append(out, "unknown key, ignored by this release: "+k)
	}
	for _, k := range m.RemovedKeys() {
		out = append(out, "stored key replaced by this file: "+k)
	}
	for _, r := range m.KeptRoles() {
		out = append(out, "held role kept as stored, this file's settings for it were not applied: "+r)
	}
	return out
}
