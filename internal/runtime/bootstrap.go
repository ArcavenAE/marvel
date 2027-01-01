package runtime

import (
	"errors"
	"log"
	"os"
)

// Outcome is what an adapter's bootstrap did (docs/design/seat-bootstrap.md
// section 5b).
type Outcome string

const (
	OutcomeDone     Outcome = "done"
	OutcomeDegraded Outcome = "degraded"
	OutcomeRefused  Outcome = "refused"
	// OutcomeNone is for an adapter that prepares nothing.
	OutcomeNone Outcome = "none"
	// OutcomeElsewhere is for an adapter whose harness marvel does prepare
	// outside Bootstrap. The result records nothing about that preparation.
	OutcomeElsewhere Outcome = "elsewhere"
)

// Step is one lever a bootstrap tried.
type Step struct {
	Name, Lever, Target string // lever: "env", "flag" or "file"
	Outcome             Outcome
	Reason              string
	Wrote               bool // false on an idempotent second run
}

// BootstrapResult is the account of one bootstrap.
type BootstrapResult struct {
	Outcome Outcome
	Steps   []Step
	Lost    []string // degraded: what the seat will lack
}

// Bootstrapper is the optional adapter interface that prepares a harness's
// first-run state for a resolved directory.
type Bootstrapper interface {
	Bootstrap(ctx *LaunchContext, dir string) (BootstrapResult, error)
}

// BootstrapRefusal is the error that stops a launch.
type BootstrapRefusal struct{ Step, Reason string }

func (r *BootstrapRefusal) Error() string { return "bootstrap " + r.Step + ": " + r.Reason }

// Bootstrap runs an adapter's bootstrap and settles what it reported. A
// refusal, as an error or as the outcome, is returned beside the result. Any
// other error, and an outcome that is not one of the constants, degrade: they
// are never read as success. With no dir the seat starts in the daemon's
// directory, so that is the one the adapter is given.
func Bootstrap(a Adapter, ctx *LaunchContext, dir string) (BootstrapResult, *BootstrapRefusal) {
	b, ok := a.(Bootstrapper)
	if !ok {
		return BootstrapResult{Outcome: OutcomeNone}, nil
	}
	if dir == "" {
		if wd, err := os.Getwd(); err == nil {
			dir = wd
		}
	}
	res, err := b.Bootstrap(ctx, dir)

	var refusal *BootstrapRefusal
	if errors.As(err, &refusal) {
		res.Outcome = OutcomeRefused
		return res, refusal
	}
	if res.Outcome == OutcomeRefused {
		reason := "the adapter reported refused and gave no reason"
		if err != nil {
			reason = err.Error()
		}
		return res, &BootstrapRefusal{Step: a.Name(), Reason: reason}
	}
	switch {
	case err != nil:
		res.Lost = append(res.Lost, err.Error())
	case res.Outcome == "":
		res.Lost = append(res.Lost, "the adapter reported no outcome")
	case res.Outcome != OutcomeDone && res.Outcome != OutcomeDegraded &&
		res.Outcome != OutcomeNone && res.Outcome != OutcomeElsewhere:
		res.Lost = append(res.Lost, "the adapter reported an unknown outcome: "+string(res.Outcome))
	default:
		return res, nil
	}
	res.Outcome = OutcomeDegraded
	log.Printf("bootstrap degraded for adapter %s in %s: %v", a.Name(), dir, res.Lost)
	return res, nil
}

// preparedElsewhere is the answer of an adapter whose harness marvel prepares
// outside Bootstrap: a seeded private home or a projected settings file.
func preparedElsewhere() (BootstrapResult, error) {
	return BootstrapResult{Outcome: OutcomeElsewhere}, nil
}

// Bootstrap records nothing about the settings projection claude is given.
func (*Claude) Bootstrap(*LaunchContext, string) (BootstrapResult, error) { return preparedElsewhere() }

// Bootstrap records nothing about the settings projection forestage is given.
func (*Forestage) Bootstrap(*LaunchContext, string) (BootstrapResult, error) {
	return preparedElsewhere()
}

// Bootstrap records nothing about codex's seeded home, folder trust included
// (codexSeeder).
func (*Codex) Bootstrap(*LaunchContext, string) (BootstrapResult, error) { return preparedElsewhere() }

// Bootstrap records nothing about opencode's seeded data home.
func (*OpenCode) Bootstrap(*LaunchContext, string) (BootstrapResult, error) {
	return preparedElsewhere()
}

// Bootstrap records nothing about goose's seeded home.
func (*Goose) Bootstrap(*LaunchContext, string) (BootstrapResult, error) { return preparedElsewhere() }

// Bootstrap records nothing about freehand's seeded home.
func (*Freehand) Bootstrap(*LaunchContext, string) (BootstrapResult, error) {
	return preparedElsewhere()
}

// Bootstrap prepares nothing for a plain command.
func (*Generic) Bootstrap(*LaunchContext, string) (BootstrapResult, error) {
	return BootstrapResult{Outcome: OutcomeNone}, nil
}

// Bootstrap prepares nothing for the simulator.
func (*Simulator) Bootstrap(*LaunchContext, string) (BootstrapResult, error) {
	return BootstrapResult{Outcome: OutcomeNone}, nil
}
