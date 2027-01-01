package main

import (
	"strings"
	"testing"
)

// What a move says is drawn like every other cell: no control character of a
// stored text reaches the terminal.
func TestPrintFailoversDrawsAMovesTextSafely(t *testing.T) {
	data := []byte(`[{"workspace":"demo","name":"p","enabled":true,"mode":"enabled","team":"alpha","accounts":["a","b"],"action":"relogin",` +
		`"move":{"state":"fault","detail":"no handoff from \u001b[31mdemo/x\u001b[0m"}}]`)
	out := captureStdout(t, func() {
		if err := printFailovers(data); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "no handoff from") || strings.ContainsRune(out, '\x1b') {
		t.Errorf("output = %q, want the fault's text with no escape character", out)
	}
}
