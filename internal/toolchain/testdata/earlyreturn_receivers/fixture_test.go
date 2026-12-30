package fixture

import (
	"os/exec"
	"runtime"
	"testing"
)

type logger struct{}

func (logger) Error(string) {}
func (logger) Fatal(string) {}
func (logger) Skip(string)  {}

// A report counts only when it is a call on a *testing.T the function holds.

// Flagged: a method with a reporting name on some other receiver does not
// report the test, so the bare return still reads as passed.

func TestEarlyOtherReceiverError(t *testing.T) {
	var l logger
	if runtime.GOOS != "linux" {
		l.Error("wrong host")
		return
	}
	t.Error("checks something")
}

func TestEarlyOtherReceiverSkip(t *testing.T) {
	var l logger
	if runtime.GOOS != "linux" {
		l.Skip("wrong host")
		return
	}
	t.Error("checks something")
}

func TestEarlyErrStringIsNotAReport(t *testing.T) {
	if _, err := exec.LookPath("nats-server"); err != nil {
		t.Log(err.Error())
		return
	}
	t.Error("checks something")
}

// Not flagged: the controls. Each reports through a *testing.T the function
// holds, under a name other than t, so a rule that looks for the name t alone
// would flag it.

func TestReportsThroughAnotherParamName(tt *testing.T) {
	if runtime.GOOS != "linux" {
		tt.Skip("linux only")
		return
	}
	tt.Error("checks something")
}

func TestReportsThroughASubtestParam(t *testing.T) {
	t.Run("sub", func(sub *testing.T) {
		if runtime.GOOS == "windows" {
			sub.Skip("not on windows")
			return
		}
		sub.Error("checks something")
	})
}

func TestReportsThroughTheTestingTB(tb testing.TB) {
	if runtime.GOOS != "linux" {
		tb.Fatalf("host %s", runtime.GOOS)
		return
	}
}
