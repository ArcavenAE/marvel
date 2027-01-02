package daemon

import (
	"testing"
	"time"
)

// The prompt marvel answers can give way to another dialog.
func TestADialogBehindTheAnsweredPromptIsSet(t *testing.T) {
	d := newDevchanWire(t)
	d.withPattern("2.1.345", wdParkedYAML)
	prompt := devchanPrompt(t)
	d.seat("a", "claude", "2.1.345", 11*time.Minute, 0)
	d.w.capture = func(string) (string, error) {
		if len(*d.sent) > 0 {
			return wdParkedScreen, nil
		}
		return prompt, nil
	}
	d.w.Once()
	if len(*d.sent) != 1 {
		t.Fatalf("sent = %v, want one answer", *d.sent)
	}
	if c := d.causes(); len(c) != 1 || c[0].Reason != "trust" {
		t.Fatalf("causes = %+v, want the trust dialog that followed the prompt", c)
	}
	d.wantEdges(1, 0)
}
