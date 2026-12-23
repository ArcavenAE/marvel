package session

import "github.com/arcavenae/marvel/internal/api"

// writeRule is everything the write block of one launch names
// (docs/design/seat-write-scope.md sections 4 and 5). Every path is a real
// path.
type writeRule struct {
	HarnessHome string
	HandoffDir  string // empty: the role declares no per-seat handoff folder
	LoginFile   string // empty: the home links to no login file
	Scope       api.WriteScope
}

// writeBlock renders the sandbox-exec rules of one scoped seat. It only ever
// denies.
func writeBlock(r writeRule) (string, error) {
	return "", nil
}

const writeBlockHeader = "; marvel: the role's write scope (docs/design/seat-write-scope.md)\n"
