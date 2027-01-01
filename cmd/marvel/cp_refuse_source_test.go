package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// A push whose source has a credential name is refused by the client, before
// it dials: cp is not for key material, and a file that is sent rests where
// the other side's seats can read it. The source is judged by the local name
// and by the path the walk reaches. There is no flag that lets it through.
//
// The test and case names go into t.TempDir, so none may hold a listed name:
// "ACredentialSource" holds "credentials".
func TestCpPushOfASecretSourceIsRefusedBeforeTheDial(t *testing.T) {
	content := []byte("made up, not a key\n")
	for label, source := range map[string]func(t *testing.T) string{
		"by its own name": func(t *testing.T) string {
			return cpSource(t, "id_ed25519", content)
		},
		"reached through a link": func(t *testing.T) string {
			return cpLink(t, "id_ed25519", content)
		},
		"under a listed folder": func(t *testing.T) string {
			file := filepath.Join(t.TempDir(), "credentials", "notes.txt")
			cpWrite(t, file, content)
			return file
		},
	} {
		t.Run(label, func(t *testing.T) {
			d := newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
			out, err := runCP(source(t), "lab:copy.txt")
			if err == nil || !strings.Contains(out, "marvel credential") {
				t.Errorf("want a refusal that points at `marvel credential`, err = %v:\n%s", err, out)
			}
			if n := len(d.requests()); n != 0 {
				t.Errorf("the daemon received %d requests, want none", n)
			}
			if strings.Contains(out, cpSum(content)) {
				t.Errorf("the client's output holds the digest of the refused file:\n%s", out)
			}
		})
	}
}

// The control: an ordinary file still goes, whatever the remote name's folder.
func TestCpPushOfAnOrdinarySourceStillGoes(t *testing.T) {
	content := []byte("ordinary text\n")
	d := newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
	out, err := runCP(cpSource(t, "notes.txt", content), "lab:copy.txt")
	if err != nil || !cpCarries(d, content) {
		t.Errorf("an ordinary push: err = %v, sent = %v\n%s", err, cpCarries(d, content), out)
	}
}
