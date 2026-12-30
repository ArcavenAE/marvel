package freehand

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The words the capture script plants in a work folder: one in its AGENTS.md,
// one in the description of a skill under .agents/skills.
const (
	agentsCanary = "quokka-agents-canary"
	skillCanary  = "narwhal-skill-canary"
)

// freehand in a folder nobody marked trusted, launched as the adapter launches
// it, sends neither the folder's AGENTS.md nor its skill to the model. The same
// run with the folder marked trusted sends both, which shows the words were
// there to be sent.
func TestFreehandUntrustedCanary(t *testing.T) {
	for _, tc := range []struct {
		name string
		sent bool
	}{{"untrusted-folder", false}, {"trusted-folder", true}} {
		t.Run(tc.name, func(t *testing.T) {
			requests, err := os.ReadFile(filepath.Join("testdata", tc.name+".requests.jsonl"))
			if err != nil || len(requests) == 0 {
				t.Fatalf("no recorded requests for a %s: %v", tc.name, err)
			}
			for _, word := range []string{agentsCanary, skillCanary} {
				if got := strings.Contains(string(requests), word); got != tc.sent {
					t.Errorf("%s: %q sent to the model = %v, want %v", tc.name, word, got, tc.sent)
				}
			}
			r, ok := result(readEvents(t, tc.name))
			if !ok || r.Status != "done" {
				t.Errorf("%s: the run did not end done: %v", tc.name, r.Status)
			}
		})
	}
}
