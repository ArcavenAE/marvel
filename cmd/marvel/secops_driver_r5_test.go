package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// The tag rule of round 4 matched a token that starts with an exclamation mark,
// and a flow map lets a tag, an anchor or an alias follow a "?" or a ":"
// directly, so the token that carries it starts with another character and
// passes (review of marvel#1804, round 5). The guard reads config.yaml as text
// and the client reads it as YAML, so the rule is not to match shapes: a file
// with an exclamation mark, an ampersand or an asterisk anywhere in it is
// refused, as the reel's own config never needs one.
func TestSecopsDriverRefusesATagAnchorOrAliasInAFlowCollection(t *testing.T) {
	inside := func(root string) string { return filepath.Join(root, "s", "h", ".marvel", "run", "marvel.sock") }
	put := func(text string) func(root string) map[string]string {
		return func(root string) map[string]string {
			writeScratchFile(t, filepath.Join(root, "s", "h", ".marvel", "config.yaml"), strings.ReplaceAll(text, "INSIDE", inside(root)))
			return nil
		}
	}
	t.Run("control: a plain config with no tag, anchor or alias character", func(t *testing.T) {
		runDriverGuard(t, put("clusters:\n  - name: scratch\n    socket: INSIDE\n")).passes(t)
	})
	t.Run("control: a plain flow map with no tag, anchor or alias character", func(t *testing.T) {
		runDriverGuard(t, put("clusters: [{name: scratch, socket: INSIDE}]\n")).passes(t)
	})
	cases := []struct{ name, text string }{
		{"a tag after a question mark in a flow map", "{?!!binary Y3VycmVudF9jbHVzdGVy: live}\nclusters: []\n"},
		{"a tag directly after a colon in a flow map", "{current:!!binary bGl2ZQ==}\nclusters: []\n"},
		{"a tag after a question mark before a socket key", "clusters: [{?!!str socket: INSIDE}]\n"},
		{"a tag as the first item of a flow list", "clusters: []\nkeys: [!!binary Y3VycmVudF9jbHVzdGVy]\n"},
		{"an anchor after a question mark in a flow map", "clusters: [{?&k name: scratch, socket: INSIDE}]\n"},
		{"an alias after a question mark in a flow map", "clusters: [{?&k name: scratch, ?*k : INSIDE}]\n"},
		{"an anchor directly after a colon in a flow map", "clusters: [{name:&k scratch, socket: INSIDE}]\n"},
		{"an alias directly after a colon in a flow map", "clusters: [{name:*k , socket: INSIDE}]\n"},
		{"an exclamation mark inside a quoted value", "clusters:\n  - name: \"scratch!\"\n    socket: INSIDE\n"},
		{"an ampersand inside a quoted value", "clusters:\n  - name: \"a&b\"\n    socket: INSIDE\n"},
		{"an asterisk inside a quoted value", "clusters:\n  - name: 'a*b'\n    socket: INSIDE\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runDriverGuard(t, put(c.text)).refused(t, "config.yaml")
		})
	}
}
