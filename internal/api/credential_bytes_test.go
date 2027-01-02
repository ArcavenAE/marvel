package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// The read surface gives the count of the bytes held for a bus seed, and
// nothing of the value.
func TestCredentialMetadataCarriesTheByteCount(t *testing.T) {
	s := NewStore()
	if err := s.CreateCredential(newCred("bus", "mxfake-0042")); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetCredential("bus")
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"get": got, "list": s.ListCredentials()} {
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), `"bytes":11`) {
			t.Errorf("%s = %s, want \"bytes\":11", name, body)
		}
		if strings.Contains(string(body), "mxfake") || strings.Contains(string(body), "0042") {
			t.Errorf("%s carries the value or a part of it", name)
		}
	}
}

// A seat secret's length reaches no get or list.
func TestASeatSecretCarriesNoByteCount(t *testing.T) {
	s := NewStore()
	c := newCred("seat-secret/bd", "mxfake-0042")
	c.Kind = CredentialSeatSecret
	if err := s.CreateCredential(c); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetCredential("seat-secret/bd")
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"get": got, "list": s.ListCredentials()} {
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), `"bytes"`) {
			t.Errorf("%s = %s, want no count for a seat secret", name, body)
		}
	}
}
