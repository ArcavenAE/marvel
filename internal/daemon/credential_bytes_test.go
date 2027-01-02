package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A credential carried across a re-exec reads the count of what is held.
func TestACarriedCredentialReadsItsByteCount(t *testing.T) {
	buf, err := encodeHandoff([]api.Credential{{
		Name: "bus/leaf", Kind: api.CredentialNATSNKeySeed, IssuedAt: time.Now().UTC(), Value: []byte("mxfake-0042"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	carried, err := decodeHandoff(buf)
	if err != nil || len(carried) != 1 {
		t.Fatalf("decode = %d credentials, %v", len(carried), err)
	}
	store := api.NewStore()
	if err := store.CreateCredential(&carried[0]); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(store.ListCredentials())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"bytes":11`) {
		t.Errorf("list after a carry = %s, want \"bytes\":11", body)
	}
}
