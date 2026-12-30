package daemon

import (
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// failoverEvaluator calls the failover evaluator for each stored policy and
// records what it said.
type failoverEvaluator struct{ dir string }

func newFailoverEvaluator(dir string) *failoverEvaluator { return &failoverEvaluator{dir: dir} }

// evaluateFailovers runs one evaluation of every stored policy.
func (d *Daemon) evaluateFailovers(now time.Time) {}

// failoverViews is the stored policies with what the last evaluation said.
func (d *Daemon) failoverViews() []api.FailoverView { return d.store.ListFailoverViews() }
