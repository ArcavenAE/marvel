package api

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

const compatibilityDoc = "../../docs/compatibility.md"

// docBlock returns the lines of the doc between <!-- name --> and
// <!-- /name -->, trimmed, blank lines dropped.
func docBlock(t *testing.T, doc, name string) []string {
	t.Helper()
	// A second block would go unread and could contradict the first.
	if n := strings.Count(doc, "<!-- "+name+" -->"); n != 1 {
		t.Fatalf("%s has %d <!-- %s --> markers, want 1", compatibilityDoc, n, name)
	}
	_, rest, ok := strings.Cut(doc, "<!-- "+name+" -->")
	if !ok {
		t.Fatalf("%s has no <!-- %s --> marker", compatibilityDoc, name)
	}
	body, _, ok := strings.Cut(rest, "<!-- /"+name+" -->")
	if !ok {
		t.Fatalf("%s has no <!-- /%s --> marker", compatibilityDoc, name)
	}
	var lines []string
	for _, l := range strings.Split(body, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// setSchemaVersion rewrites the version stamp of a closed store. A nil version
// removes the stamp.
func setSchemaVersion(t *testing.T, path string, version *uint64) {
	t.Helper()
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Update(func(tx *bolt.Tx) error {
		meta := tx.Bucket(bucketMeta)
		if version == nil {
			return meta.Delete(metaKeySchemaVersion)
		}
		return meta.Put(metaKeySchemaVersion, encodeUint64(*version))
	}); err != nil {
		t.Fatal(err)
	}
}

func stamp(t *testing.T, path string) string {
	t.Helper()
	db, err := bolt.Open(path, 0o600, &bolt.Options{ReadOnly: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	out := "none"
	if err := db.View(func(tx *bolt.Tx) error {
		if raw := tx.Bucket(bucketMeta).Get(metaKeySchemaVersion); raw != nil {
			out = fmt.Sprint(decodeUint64(raw))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// observeOpen opens the store the way a daemon started in cwd does, and reports
// what an operator would find afterwards as one row of the doc's table.
func observeOpen(t *testing.T, name, path, cwd string) string {
	t.Helper()
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(prev)

	bak := path + ".v1.bak"
	_, statErr := os.Lstat(bak)
	hadBackup := statErr == nil
	before := stamp(t, path)

	s := NewStore()
	openErr := s.OpenBoltWithOptions(path, BoltOptions{LegacyCwd: cwd})
	result := "opens"
	if openErr != nil {
		result = "refused"
	} else if err := s.CloseBolt(); err != nil {
		t.Fatal(err)
	}

	backup := "none"
	_, statErr = os.Lstat(bak)
	switch {
	case hadBackup && statErr == nil:
		backup = "already there"
	case statErr == nil:
		backup = "written"
	case !errors.Is(statErr, os.ErrNotExist):
		t.Fatal(statErr)
	}
	// The migration is the only step the doc describes as silent, so any line
	// that names the migration or its backup counts.
	said := "no"
	if out := logged.String(); strings.Contains(out, "migrat") || strings.Contains(out, ".v1.bak") {
		said = "yes"
	}
	return fmt.Sprintf("| %s | %s | %s | %s | %s |", name, result, before+" then "+stamp(t, path), backup, said)
}

// newStore writes a store of the current schema and closes it.
func newStore(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	s := NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	return path
}

// docs/compatibility.md says what a daemon does with each kind of store on
// disk. This test makes each kind, opens it, and requires the doc's table and
// schema number to say what happened.
func TestUpgradeDocMatchesSchemaBehavior(t *testing.T) {
	raw, err := os.ReadFile(compatibilityDoc)
	if err != nil {
		t.Fatalf("no upgrade and rollback doc: %v", err)
	}
	doc := string(raw)

	wantSchema := []string{fmt.Sprintf("This build writes store schema **%d**.", boltSchemaVersion)}
	if got := docBlock(t, doc, "store-schema"); !slices.Equal(got, wantSchema) {
		t.Errorf("store-schema block = %q, want %q", got, wantSchema)
	}

	withVersion := func(v uint64) string {
		path := newStore(t)
		setSchemaVersion(t, path, &v)
		return path
	}
	v1 := func() string {
		path := filepath.Join(t.TempDir(), "marvel.bolt")
		writeV1(t, path, standardV1())
		return path
	}
	unstamped := newStore(t)
	setSchemaVersion(t, unstamped, nil)
	leftover := v1()
	if err := os.WriteFile(leftover+".v1.bak", []byte("an earlier backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	const cwd = "/srv/marvel"

	rows := []string{
		observeOpen(t, "newer than this build", withVersion(boltSchemaVersion+1), cwd),
		observeOpen(t, "current", newStore(t), cwd),
		observeOpen(t, "version 1", v1(), cwd),
		observeOpen(t, "version 1, backup file already there", leftover, cwd),
		observeOpen(t, "version 1 with a team that has no directory, daemon started in /", v1(), "/"),
		observeOpen(t, "no version stamp", unstamped, cwd),
		observeOpen(t, "version stamp of 0", withVersion(0), cwd),
	}
	want := append([]string{
		"| Store on disk | Daemon start | Version stamp | Backup file | Migration logged |",
		"|---|---|---|---|---|",
	}, rows...)
	if got := docBlock(t, doc, "store-open"); !slices.Equal(got, want) {
		t.Errorf("store-open table in %s does not match what the code does.\ndoc:\n%s\ncode:\n%s",
			compatibilityDoc, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	if got, err := os.ReadFile(leftover + ".v1.bak"); err != nil || string(got) != "an earlier backup" {
		t.Errorf("the earlier backup reads %q (%v), want it untouched", got, err)
	}

	// The backup is the only way back to a version 1 binary, so the doc names
	// the file the code writes.
	path := v1()
	observeOpen(t, "version 1", path, cwd)
	if v, _ := readRaw(t, path+".v1.bak"); v != 1 {
		t.Fatalf("backup schema = %d, want 1", v)
	}
	wantBackup := []string{"A migration writes its backup to `<store>.v1.bak`."}
	if got := docBlock(t, doc, "store-backup"); !slices.Equal(got, wantBackup) {
		t.Errorf("store-backup block = %q, want %q", got, wantBackup)
	}
}
