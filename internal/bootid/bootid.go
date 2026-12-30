// Package bootid names the running boot of this computer for grouping the
// vitals of daemons that share a kernel (docs/design/host-name-display.md
// section 3.1). The boot id is random and new at each boot: it is not a
// permanent id of the computer. Only its hash leaves this package.
package bootid

// Sources are the reads Hash may make, so a test can stand in for the kernel.
type Sources struct {
	OS       string
	Sysctl   func(name string) (string, error)
	ReadFile func(path string) ([]byte, error)
}

// Host is the running host's sources.
func Host() Sources { return Sources{} }

// Hash is the hashed boot id, or "" when there is none to send.
func Hash(s Sources) string { return "" }
