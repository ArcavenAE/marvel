package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The host's config holds the library folders and the accepted list, and a
// write by marvel keeps both.
func TestCompaniesSectionIsReadAndKept(t *testing.T) {
	doc := []byte("companies:\n  roots: [/srv/libs]\n  accepted:\n    - {name: acme-roles, version: v1, hash: abc}\n")
	var c Config
	if err := yaml.Unmarshal(doc, &c); err != nil {
		t.Fatal(err)
	}
	want := []AcceptedLibrary{{Name: "acme-roles", Version: "v1", Hash: "abc"}}
	if !reflect.DeepEqual(c.Companies.Roots, []string{"/srv/libs"}) || !reflect.DeepEqual(c.Companies.Accepted, want) {
		t.Fatalf("companies section not read: roots %v accepted %v", c.Companies.Roots, c.Companies.Accepted)
	}
	out, err := yaml.Marshal(&c)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	var back Config
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Companies.Accepted, want) {
		t.Fatalf("accepted list lost on write: %s", out)
	}
}

// A key an entry of the list carries and this marvel does not know survives a
// write.
func TestAcceptedEntryKeepsUnknownKeys(t *testing.T) {
	var c Config
	if err := yaml.Unmarshal([]byte("companies:\n  accepted:\n    - {name: a, version: v, hash: h, signed_by: someone}\n"), &c); err != nil {
		t.Fatal(err)
	}
	out, err := yaml.Marshal(&c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "signed_by: someone") {
		t.Fatalf("unknown key of an accepted entry lost on write: %s", out)
	}
}
