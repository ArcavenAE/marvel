package api

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// The record is "not persisted": no save of its session writes it.
func TestASessionSaveDoesNotWriteTheBlockedRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s := NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(&Session{Name: "a", Workspace: "ws", Team: "t", Role: "r"}); err != nil {
		t.Fatal(err)
	}
	s.UpdateBlocked("ws/a", func(b *Blocked) {
		b.Causes = []BlockedCause{{Kind: BlockedDialog, Source: BlockedFromScreen, Reason: "trust", Tool: "toolname-marker", CallID: "callid-marker"}}
	})
	if err := s.UpdateSession("ws/a", func(sess *Session) error { sess.State = SessionRunning; return nil }); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSession("ws/a")
	if err != nil {
		t.Fatal(err)
	}
	// What is served still carries it: only the stored form leaves it out.
	served, err := json.Marshal(got)
	if err != nil || !bytes.Contains(served, []byte("callid-marker")) {
		t.Fatalf("control: the served session must show the record, got %s, %v", served, err)
	}
	if err := s.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var stored []byte
	if err := db.View(func(tx *bolt.Tx) error {
		stored = bytes.Clone(tx.Bucket(bucketSessions).Get([]byte("ws/a")))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(stored) == 0 {
		t.Fatal("control: no stored session")
	}
	for _, word := range []string{"callid-marker", "toolname-marker", `"blocked"`} {
		if bytes.Contains(stored, []byte(word)) {
			t.Errorf("the stored session holds %s: %s", word, stored)
		}
	}
}
