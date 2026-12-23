package main

import (
	"context"
	"errors"
	"io/fs"
	"os/exec"
	"regexp"
	"strconv"
	"time"
)

// doctorRunTimeout bounds every program doctor runs. A status command that
// hangs must not hang doctor.
const doctorRunTimeout = 10 * time.Second

var errDoctorTimeout = errors.New("timed out")

// runBounded runs a program and returns its combined output. WaitDelay closes
// the pipes if a child of the killed program still holds them.
func runBounded(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), doctorRunTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return string(out), errDoctorTimeout
	}
	return string(out), err
}

const loginNotFound = "unknown: not found on PATH, so its login was not asked"

type loginState int

const (
	loginUnknown loginState = iota
	loginIn
	loginOut
)

// harnessLogin is a harness's own read-only status command and how to read its
// answer. read gets the output and whether the command exited 0. An answer it
// does not recognize is loginUnknown, never loginIn. The output can name an
// account, so none of it is ever printed.
type harnessLogin struct {
	args  []string
	login string
	read  func(out string, ok bool) loginState
}

var (
	claudeLoggedIn      = regexp.MustCompile(`"loggedIn"\s*:\s*(true|false)`)
	codexLoggedIn       = regexp.MustCompile(`(?m)^(Logged in using |API key configured)`)
	codexLoggedOut      = regexp.MustCompile(`(?m)^Not logged in`)
	opencodeCredentials = regexp.MustCompile(`\b(\d+) credentials?\b`)
	opencodeEnvKeys     = regexp.MustCompile(`\b\d+ environment variables?\b`)
	freehandLoggedIn    = regexp.MustCompile(`(?m)^(Signed in with ChatGPT|API key \S+: |GitHub Copilot: configured)`)
	freehandSignedOut   = regexp.MustCompile(`(?m)^Not signed in with ChatGPT`)
	freehandNoKeys      = regexp.MustCompile(`(?m)^No API keys`)
)

// harnessLogins maps a harness program to its status command. doctor asks only
// that command and never reads a credential file. A harness absent from the map
// has no status command doctor knows, and reads as skipped.
var harnessLogins = map[string]harnessLogin{
	"claude": {[]string{"auth", "status"}, "claude auth login", func(out string, ok bool) loginState {
		m := claudeLoggedIn.FindStringSubmatch(out)
		switch {
		case m == nil:
			return loginUnknown
		case m[1] == "false":
			return loginOut
		case ok:
			return loginIn
		}
		return loginUnknown
	}},
	"codex": {[]string{"login", "status"}, "codex login", func(out string, ok bool) loginState {
		switch {
		case ok && codexLoggedIn.MatchString(out):
			return loginIn
		case !ok && codexLoggedOut.MatchString(out):
			return loginOut
		}
		return loginUnknown
	}},
	// opencode exits 0 whatever it holds, so the count is the answer. A provider
	// key in doctor's own environment says nothing about a seat's.
	"opencode": {[]string{"auth", "list"}, "opencode auth login", func(out string, ok bool) loginState {
		m := opencodeCredentials.FindStringSubmatch(out)
		if !ok || m == nil {
			return loginUnknown
		}
		n, err := strconv.Atoi(m[1])
		switch {
		case err != nil:
			return loginUnknown
		case n > 0:
			return loginIn
		case opencodeEnvKeys.MatchString(out):
			return loginUnknown
		}
		return loginOut
	}},
	"freehand": {[]string{"status"}, "freehand login", func(out string, ok bool) loginState {
		switch {
		case ok && freehandLoggedIn.MatchString(out):
			return loginIn
		case !ok && freehandSignedOut.MatchString(out) && freehandNoKeys.MatchString(out):
			return loginOut
		}
		return loginUnknown
	}},
}

// askLogin runs one status command and writes its line.
func askLogin(r *doctorReport, in doctorInput, base, prog string, h harnessLogin) {
	name := "login " + base
	out, err := in.Run(prog, h.args...)
	switch {
	case errors.Is(err, errDoctorTimeout):
		r.line(statWarn, name, "unknown: the status command did not answer within "+doctorRunTimeout.String(), "")
		return
	case errors.Is(err, fs.ErrNotExist):
		r.line(statSkip, name, loginNotFound, "")
		return
	}
	switch h.read(out, err == nil) {
	case loginIn:
		r.line(statPass, name, "logged in", "")
	case loginOut:
		r.line(statFail, name, "not logged in", "log in with `"+h.login+"`")
	default:
		r.line(statWarn, name, "unknown: the status command failed, or its answer was not understood", "")
	}
}
