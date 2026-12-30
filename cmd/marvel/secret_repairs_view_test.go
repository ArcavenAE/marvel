package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// I-872 S3: what an operator sees of the secret-file restores. describe session
// says how many there have been and the last one; HEALTH keeps a restore that
// failed, on every healthcheck type, beside the S4 refusal suffix.

func TestDescribeSessionShowsSecretRepairs(t *testing.T) {
	last := time.Date(2026, 11, 29, 5, 30, 0, 0, time.UTC)
	raw, err := json.Marshal(api.Session{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, SecretRepairs: 2, SecretRepairLast: last, SecretRepairCause: "fingerprint-changed",
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := withSecretRepairs(raw)
	if err != nil {
		t.Fatalf("withSecretRepairs: %v", err)
	}

	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := "secret repairs: 2, last 2026-11-29T05:30:00Z fingerprint-changed"
	if got["secret_repairs_summary"] != want {
		t.Errorf("secret_repairs_summary = %v, want %q", got["secret_repairs_summary"], want)
	}

	clean, err := json.Marshal(api.Session{Name: "agent-1", Workspace: "ws", State: api.SessionRunning})
	if err != nil {
		t.Fatal(err)
	}
	out, err = withSecretRepairs(clean)
	if err != nil {
		t.Fatalf("withSecretRepairs on a seat with no restore: %v", err)
	}
	var none map[string]any
	if err := json.Unmarshal(out, &none); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, present := none["secret_repairs_summary"]; present {
		t.Errorf("a seat with no restore shows a secret_repairs_summary: %v", none["secret_repairs_summary"])
	}
}

func TestTheHealthCellShowsAFailedRepair(t *testing.T) {
	for _, health := range []api.HealthState{api.HealthAlive, api.HealthHealthy, ""} {
		s := refusedSeat("agent-0", health, "")
		s.RefusedCount = 0
		s.SecretRepairFailed = "token-not-held"
		table := renderSessionTable([]api.Session{s})
		want := string(health)
		if want == "" {
			want = "unknown"
		}
		want += " (repair failed: token-not-held)"
		if got := column(t, table, "HEALTH"); got != want {
			t.Errorf("HEALTH for health %q = %q, want %q", health, got, want)
		}
	}
}
