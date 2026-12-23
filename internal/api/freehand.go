package api

// FreehandRuntime is the runtime.freehand table of a role on the freehand
// adapter.
type FreehandRuntime struct {
	// Guard is the absolute path of the executable freehand runs before every
	// shell command (its pre_bash hook).
	Guard string `toml:"guard,omitempty" yaml:"guard,omitempty"`
}
