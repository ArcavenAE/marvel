package runtime

// Freehand is the adapter for the freehand CLI
// (docs/design/freehand-posture-f3.md).
type Freehand struct{}

func (f *Freehand) Name() string { return "freehand" }

func (f *Freehand) Prepare(ctx *LaunchContext) (*LaunchResult, error) {
	return &LaunchResult{Command: resolveCommand(&ctx.Session.Runtime), Env: baseEnv(ctx)}, nil
}
