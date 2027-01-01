package main

import (
	"strings"
	"testing"
)

// get failovers names which roles of a stopped move are on which account.
func TestPrintFailoversShowsWhereAStoppedMoveLeftEachRole(t *testing.T) {
	const placed = "on ultra-b: builder; on ultra-a: supervisor"
	data := []byte(`[{"workspace":"demo","name":"alpha-off-ultra","enabled":true,"mode":"enabled","team":"alpha",` +
		`"accounts":["ultra-a","ultra-b"],"action":"relogin",` +
		`"move":{"state":"stopped","detail":"the policy is held; ` + placed + `"}}]`)
	out := captureStdout(t, func() {
		if err := printFailovers(data); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, placed) {
		t.Errorf("output lacks %q:\n%s", placed, out)
	}
}

func TestFailoverClearHelpSaysMovedRolesGoBack(t *testing.T) {
	cmd := failoverCmd()
	help := cmd.Long
	for _, sub := range cmd.Commands() {
		if sub.Name() == "clear" {
			help += "\n" + sub.Short + "\n" + sub.Long
		}
	}
	if !strings.Contains(strings.Join(strings.Fields(help), " "), "back at their next start") {
		t.Errorf("the help of failover clear does not say moved roles go back at their next start:\n%s", help)
	}
}
