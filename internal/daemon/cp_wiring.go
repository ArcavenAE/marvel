package daemon

// CPWiring is what a daemon needs to build its cp service
// (docs/design/marvel-cp.md, section 12, P8). The zero value builds none, as
// for a daemon built directly in a test.
type CPWiring struct {
	// PolicyPath is the owner's policy file (A1).
	PolicyPath string
	// AuditFile is the cp audit file (U1).
	AuditFile string
	// Home, RunDir and CompanyStore are marvel's own directories that no jail
	// may meet (C12).
	Home         string
	RunDir       string
	CompanyStore string

	// env replaces the guard's seams to the host, so a test can say who owns a
	// file without privileges.
	env cpEnv
}
