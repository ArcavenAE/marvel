package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// The session record's part of the list of refusals
// (docs/design/blocked-state.md section 2): every refused call, whether or not
// it blocked. Read as JSON, as a client reads it.

type listedRefusal struct {
	At     time.Time `json:"at"`
	Source string    `json:"source"`
	Tool   string    `json:"tool"`
	CallID string    `json:"call_id"`
	Reason string    `json:"reason"`
}

func (r *txRig) listed() []listedRefusal {
	r.t.Helper()
	b, err := json.Marshal(r.get("a"))
	if err != nil {
		r.t.Fatal(err)
	}
	var s struct {
		Blocked struct {
			Refusals []listedRefusal `json:"refusals"`
		} `json:"blocked"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		r.t.Fatal(err)
	}
	return s.Blocked.Refusals
}

func TestARecordRefusalIsListedBeforeItBlocks(t *testing.T) {
	r := followRig(t)
	at := r.now.Add(-time.Minute)
	r.add(recCall(r.ago(2*time.Minute), "c1", "Bash"), recRefused(at.Format(time.RFC3339Nano), "c1", "Deploy"))
	r.pass()
	r.wantNoCause()
	want := listedRefusal{Source: "session-record", Tool: "Bash", CallID: "c1", Reason: "Deploy"}
	got := r.listed()
	if len(got) != 1 || !got[0].At.Equal(at) {
		t.Fatalf("list = %+v, want the one at %s", got, at)
	}
	got[0].At = time.Time{}
	if got[0] != want {
		t.Fatalf("refusal = %+v, want %+v", got[0], want)
	}
	r.pass()
	if got := r.listed(); len(got) != 1 {
		t.Fatalf("list after a second pass = %+v, want no double", got)
	}
}

// Two refusals whose ids are emptied, at one time, are two, also after the
// record is read again from its start.
func TestTheRecordListHasNoDoublesAndMergesNothing(t *testing.T) {
	r := followRig(t)
	at := r.ago(8 * time.Minute)
	lines := []string{
		recCall(r.ago(9*time.Minute), "bad id; 1", "Bash"), recCall(r.ago(9*time.Minute), "bad id; 2", "Bash"),
		recRefused(at, "bad id; 1", "Deploy"), recRefused(at, "bad id; 2", "Deploy"),
	}
	path := r.write("-proj", txSession, lines...)
	r.pass()
	if got := r.listed(); len(got) != 2 || got[0].CallID != "" || got[1].CallID != "" {
		t.Fatalf("list = %+v, want two with emptied ids", got)
	}
	next := path + ".next"
	if err := os.WriteFile(next, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if got := r.listed(); len(got) != 2 {
		t.Fatalf("list after a reread = %+v, want the same two", got)
	}
}

func TestTheRecordListKeepsTheNewestTwenty(t *testing.T) {
	r := followRig(t)
	for i := range 21 {
		id := fmt.Sprintf("c%d", i)
		r.add(recCall(r.ago(20*time.Minute), id, "Bash"), recRefused(r.ago(19*time.Minute), id, "Deploy"))
	}
	r.pass()
	r.wantCause("c20")
	got := r.listed()
	if len(got) != 20 || got[0].CallID != "c1" || got[19].CallID != "c20" {
		t.Fatalf("list = %+v, want c1 to c20", got)
	}
}
