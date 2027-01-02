package main

import (
	"strings"
	"testing"
)

// After clear the listing names no role, so the commands are copied first.
func TestTheClearHelpSaysToCopyTheCommandsFirst(t *testing.T) {
	help := strings.Join(strings.Fields(failoverCmd().Long), " ")
	for _, want := range []string{"copy the commands the listing shows", "wait until the team's shift or seat replacement has ended"} {
		if !strings.Contains(help, want) {
			t.Errorf("help lacks %q:\n%s", want, help)
		}
	}
}
