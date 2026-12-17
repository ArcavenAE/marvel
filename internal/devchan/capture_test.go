package devchan

// The raw capture of a claude 2.1.345 development-channels prompt, as the
// director captured it with escapes and colors (80 columns), and its stripped
// form. The stripped form is the one the daemon reads: the watchdog captures
// with capture-pane -p -J, which prints no escape, and panestate.Normalize
// refuses any ESC byte. devchan matches the stripped form and only that one.

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/panestate"
)

const (
	rawCapture      = "testdata/claude-2.1.345-dev-channels.raw"
	strippedCapture = "testdata/claude-2.1.345-dev-channels.txt"
	// rawCaptureSHA256 is the hash of the capture as received.
	rawCaptureSHA256 = "11a0556545db63bff0a4eaaf5f3193bbfe885ba2854e324cfc756889e96a7358"
)

var sgr = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTheRawCaptureIsTheOneRecordedAndTheStrippedFormDerivesFromIt(t *testing.T) {
	raw := read(t, rawCapture)
	sum := sha256.Sum256([]byte(raw))
	if got := hex.EncodeToString(sum[:]); got != rawCaptureSHA256 {
		t.Fatalf("raw capture sha256 = %s, want %s", got, rawCaptureSHA256)
	}
	if n := strings.Count(strings.SplitN(raw, "\n", 2)[0], "─"); n != 80 {
		t.Fatalf("the rule line has %d box-drawing characters, want 80", n)
	}
	if got := sgr.ReplaceAllString(raw, ""); got != read(t, strippedCapture) {
		t.Fatalf("the stripped form is not the raw capture with its color sequences removed")
	}
}

// The watchdog reads the stripped form: it parks the seat on this pattern.
func TestTheStrippedCaptureReadsParkedOther(t *testing.T) {
	res := parkedAt(t, read(t, strippedCapture))
	if res.State != panestate.StateParked || res.PatternID != PatternID || res.Reason != "other" {
		t.Fatalf("result = %+v, want parked by %s with reason other", res, PatternID)
	}
}

// The raw form never reaches the answer: Normalize refuses an escape, so the
// watchdog classifies nothing from it, and the answer, handed it with a parked
// verdict, still sends no key because its channel line does not read exactly.
func TestTheRawCaptureIsNeverClassifiedOrAnswered(t *testing.T) {
	raw := read(t, rawCapture)
	if _, err := panestate.Normalize("%9", raw); err == nil {
		t.Fatal("Normalize accepted a capture with escapes")
	}
	r := newRig(t)
	good := parkedAt(t, read(t, strippedCapture))
	r.a.Parked(seat(false), raw, good)
	if len(r.sent) != 0 {
		t.Fatalf("a key was sent for the raw capture: %v", r.sent)
	}
}

func TestTheRealPromptIsAnsweredOnceAndConfirmed(t *testing.T) {
	r := newRig(t)
	raw := read(t, strippedCapture)
	res := parkedAt(t, raw)
	r.a.Parked(seat(false), raw, res)
	r.a.Parked(seat(false), raw, res)
	if len(r.sent) != 1 || r.sent[0] != "%9" {
		t.Fatalf("sent = %v, want one answer to pane %%9", r.sent)
	}
	if evs := r.kinds(events.KindSessionInjected); len(evs) != 1 {
		t.Fatalf("injected events = %+v, want one", evs)
	}
}
