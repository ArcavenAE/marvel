package main

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/arcavenae/marvel/internal/api"
)

// blockedCell is the BLOCKED cell: the shown cause, "-" where a measurable seat
// has none, and "n/m" where no source is measurable for the seat.
func blockedCell(s api.Session) string {
	if s.Blocked == nil {
		return "n/m"
	}
	shown, ok := s.Blocked.Shown()
	switch {
	case ok && len(s.Blocked.Causes) > 1:
		return fmt.Sprintf("%s:%s +%d", shown.Kind, shown.Reason, len(s.Blocked.Causes)-1)
	case ok:
		return fmt.Sprintf("%s:%s", shown.Kind, shown.Reason)
	case len(s.Blocked.Fed) > 0:
		return "-"
	}
	return "n/m"
}

// withBlockedSources adds to a described session each source and whether it is
// fed for this seat.
func withBlockedSources(result json.RawMessage) (json.RawMessage, error) {
	var s api.Session
	if err := json.Unmarshal(result, &s); err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(result, &doc); err != nil {
		return nil, err
	}
	sources := map[api.BlockedSource]string{}
	for _, src := range api.BlockedSources {
		sources[src] = "not measurable"
		if s.Blocked != nil && slices.Contains(s.Blocked.Fed, src) {
			sources[src] = "fed"
		}
	}
	doc["blocked_sources"] = sources
	return json.Marshal(doc)
}
