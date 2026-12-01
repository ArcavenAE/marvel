package main

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// withSecretRepairs adds the "secret repairs: N, last <time> <cause>" line to a
// described session that has had a secret file restored. A seat with none, and
// a reply that is not one session, come back as they were.
func withSecretRepairs(raw []byte) ([]byte, error) {
	if !isJSONObject(raw) {
		return raw, nil
	}
	var s api.Session
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("decode session for secret repairs: %w", err)
	}
	out := raw
	if s.LegacyPath != "" {
		note := "this seat was cast before its secret files were recorded by path (" + s.LegacyPath + "); its token cannot be restored in place, so re-cast it to move it to the recorded layout"
		var err error
		if out, err = withField(out, "legacy_path_note", note); err != nil {
			return nil, err
		}
	}
	if s.SecretRepairs == 0 {
		return out, nil
	}
	line := fmt.Sprintf("secret repairs: %d, last %s %s", s.SecretRepairs, s.SecretRepairLast.UTC().Format(time.RFC3339), s.SecretRepairCause)
	return withField(out, "secret_repairs_summary", line)
}
