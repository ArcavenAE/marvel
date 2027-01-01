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
	flat := strings.Join(strings.Fields(help), " ")
	for _, want := range []string{"back at their next start", "marvel shift <team> --role <role>", "first login"} {
		if !strings.Contains(flat, want) {
			t.Errorf("the help of failover clear lacks %q:\n%s", want, help)
		}
	}
}
