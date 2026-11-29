package tmux

import (
	"testing"

	"github.com/arcavenae/marvel/internal/proctable"
)

const ttyA, ttyB = 0x1000005, 0x1000007

func TestForegroundOfTakesTheGroupLeader(t *testing.T) {
	procs := []proctable.Proc{
		{Pid: 100, Ppid: 1, Pgid: 100, Tpgid: 200, Tty: ttyA, Comm: "zsh"},
		{Pid: 200, Ppid: 100, Pgid: 200, Tpgid: 200, Tty: ttyA, Comm: "vim"},
		{Pid: 201, Ppid: 200, Pgid: 200, Tpgid: 200, Tty: ttyA, Comm: "helper"},
	}
	if got := foregroundOf(procs, ttyA); got != "vim" {
		t.Errorf("foregroundOf = %q, want the leader of the foreground group, vim", got)
	}
}

func TestForegroundOfFallsBackToAnyMemberOfTheGroup(t *testing.T) {
	procs := []proctable.Proc{
		{Pid: 100, Ppid: 1, Pgid: 100, Tpgid: 300, Tty: ttyA, Comm: "zsh"},
		{Pid: 301, Ppid: 100, Pgid: 300, Tpgid: 300, Tty: ttyA, Comm: "cat"},
	}
	if got := foregroundOf(procs, ttyA); got != "cat" {
		t.Errorf("foregroundOf = %q, want a member of the foreground group, cat", got)
	}
}

func TestForegroundOfIgnoresOtherTerminalsAndNoForeground(t *testing.T) {
	procs := []proctable.Proc{
		{Pid: 100, Pgid: 100, Tpgid: 100, Tty: ttyB, Comm: "other"},
		{Pid: 101, Pgid: 101, Tpgid: 0, Tty: ttyA, Comm: "nofg"},
		{Pid: 102, Pgid: 102, Tpgid: -1, Tty: ttyA, Comm: "nofg2"},
	}
	if got := foregroundOf(procs, ttyA); got != "" {
		t.Errorf("foregroundOf = %q, want empty when no process of the terminal is in its foreground group", got)
	}
	// The same list answers for the terminal that does have a foreground group.
	if got := foregroundOf(procs, ttyB); got != "other" {
		t.Errorf("foregroundOf(other terminal) = %q, want other", got)
	}
}

func TestForegroundOfDropsALoginShellDash(t *testing.T) {
	procs := []proctable.Proc{{Pid: 100, Pgid: 100, Tpgid: 100, Tty: ttyA, Comm: "-zsh"}}
	if got := foregroundOf(procs, ttyA); got != "zsh" {
		t.Errorf("foregroundOf = %q, want zsh", got)
	}
}
