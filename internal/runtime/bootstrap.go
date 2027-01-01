package runtime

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

// Bootstrap runs an adapter's bootstrap and settles what it reported.
func Bootstrap(a Adapter, ctx *LaunchContext, dir string) (BootstrapResult, *BootstrapRefusal) {
	return BootstrapResult{}, nil
}
