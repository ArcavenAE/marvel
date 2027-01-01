package main

import (
	"encoding/json"

	"github.com/arcavenae/marvel/internal/api"
)

// blockedCell is the BLOCKED cell: the shown cause, "-" where a measurable seat
// has none, and "n/m" where no source is measurable for the seat.
func blockedCell(s api.Session) string {
	return ""
}

// withBlockedSources adds to a described session each source and whether it is
// fed for this seat.
func withBlockedSources(result json.RawMessage) (json.RawMessage, error) {
	return result, nil
}
