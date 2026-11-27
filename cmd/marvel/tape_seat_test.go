package main

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemon"
	"github.com/arcavenae/marvel/internal/usage"
)

// The stand-in seat (scripts/tape-seat.sh) plays an agent on the M1, E2 and M2
// tapes, with no model and no login. It reports through "marvel ctx-forward",
// so these tests hold its payload to what that forwarder accepts, and its loop
// to what a tape needs from a seat (aae-orc-90kp4).

const tapeSeatScript = "../../scripts/tape-seat.sh"

// tapeSeatCommand runs the seat with an environment built from nothing: HOME,
// PATH and what the test adds, so no MARVEL_ variable of the caller can point
// it at a real daemon.
func tapeSeatCommand(t *testing.T, home, path string, extra []string, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "/bin/bash", append([]string{tapeSeatScript}, args...)...)
	cmd.Env = append([]string{"HOME=" + home, "PATH=" + path}, extra...)
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

const tapeSeatSystemPath = "/usr/bin:/bin"

// tapeSeatPayload is the payload the seat would forward on its tick'th report.
func tapeSeatPayload(t *testing.T, tick int, extra []string, args ...string) []byte {
	t.Helper()
	args = append(append([]string{}, args...), "--print-payload", strconv.Itoa(tick))
	cmd := tapeSeatCommand(t, t.TempDir(), tapeSeatSystemPath, extra, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("tape-seat.sh %v printed no payload: %v %s; the stand-in seat must print the payload it forwards", args, err, stderr.String())
	}
	return out
}

// fakeMarvel puts a "marvel" on a PATH of its own that records each call and
// the payload it was given.
func fakeMarvel(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	body := "#!/bin/sh\necho \"$*\" >>\"$HOME/marvel-calls\"\ncat >\"$HOME/payload.$$\"\n"
	if err := os.WriteFile(filepath.Join(bin, "marvel"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin + ":" + tapeSeatSystemPath
}

func TestTapeSeatPayloadIsForwarded(t *testing.T) {
	for _, tick := range []int{1, 5, 50} {
		raw := tapeSeatPayload(t, tick, nil, "--window", "200000")
		line, _, model, tokens, window, send := renderForward(raw)
		if !send || strings.Contains(line, "CTX ?") {
			t.Fatalf("tick %d: ctx-forward does not forward the payload (send=%v, line %q):\n%s", tick, send, line, raw)
		}
		if model != "stand-in" {
			t.Errorf("tick %d: model %q, want %q so no tape implies a real model", tick, model, "stand-in")
		}
		if tokens <= 0 || window != 200000 {
			t.Errorf("tick %d: tokens %d window %d, want tokens above 0 against the 200000 window", tick, tokens, window)
		}
		windows := claudeAccountWindows(raw)
		got := map[string]bool{}
		for _, w := range windows {
			got[w.Name] = w.UsedPercent != nil && w.ResetsAt.After(time.Now())
		}
		if !got["five_hour"] || !got["seven_day"] {
			t.Errorf("tick %d: account windows %v, want five_hour and seven_day, each with a percentage and a future reset", tick, got)
		}
		if cost, _ := statuslineTotals(raw); cost == nil || *cost <= 0 {
			t.Errorf("tick %d: no cost total, so the COST column would read empty", tick)
		}
	}
}

func TestTapeSeatReportsTheFiguresItIsGiven(t *testing.T) {
	raw := tapeSeatPayload(t, 1, nil, "--window", "200000", "--five-hour", "82", "--seven-day", "40", "--cost", "3.50")
	want := map[string]float64{"five_hour": 82, "seven_day": 40}
	seen := 0
	for _, w := range claudeAccountWindows(raw) {
		if w.UsedPercent != nil && *w.UsedPercent == want[w.Name] {
			seen++
		}
	}
	if seen != len(want) {
		t.Errorf("the payload does not carry the account figures it was given (%v):\n%s", want, raw)
	}
	if cost, _ := statuslineTotals(raw); cost == nil || *cost != 3.50 {
		t.Errorf("the payload does not carry the cost it was given (3.50):\n%s", raw)
	}
}

// M1 shows one handoff: the first seat fills its window past the trigger, and
// the successor stays under it, so the shift does not repeat.
func TestTapeSeatClimbCrossesTheM1TriggerOnce(t *testing.T) {
	role := tapeManifestRoles(t, "m1")[0]
	window := role.Runtime.ContextWindow
	if role.Shift == nil || window <= 0 {
		t.Fatal("docs/media/m1.toml declares no shift or no context window, so there is no trigger to climb to")
	}
	trigger := window - role.Shift.HeadroomTokens
	args := role.Runtime.Args
	occupancy := func(tick int, extra ...string) int {
		_, _, _, tokens, _, _ := renderForward(tapeSeatPayload(t, tick, extra, args...))
		return tokens
	}
	if got := occupancy(1); got <= 0 || got > trigger {
		t.Fatalf("the first report holds %d tokens, want some and at most the trigger %d", got, trigger)
	}
	crossed := 0
	for tick := 2; tick <= 30; tick++ {
		if occupancy(tick) > trigger {
			crossed = tick
			break
		}
	}
	if crossed == 0 {
		t.Errorf("30 reports never pass the trigger %d, so the tape's handoff is never asked", trigger)
	}
	for _, tick := range []int{1, 30, 1000} {
		if got := occupancy(tick, "MARVEL_PREDECESSOR=demo/crew-worker-g1-0"); got <= 0 || got > trigger {
			t.Errorf("a successor's report %d holds %d tokens, want some and at most the trigger %d", tick, got, trigger)
		}
	}
}

// What the seat sends has to give the daemon a window and a token count on the
// session, fresh: that is what the context-pressure trigger reads. The payload
// goes through the real ctx-forward, and the heartbeat into a store with the
// daemon's own window resolver.
func TestTapeSeatReadingArmsTheM1Trigger(t *testing.T) {
	role := tapeManifestRoles(t, "m1")[0]
	window := role.Runtime.ContextWindow
	if role.Shift == nil || window <= 0 {
		t.Fatal("docs/media/m1.toml declares no shift or no context window, so there is no trigger to arm")
	}
	trigger := window - role.Shift.HeadroomTokens
	var payload []byte
	for tick := 1; tick <= 30 && payload == nil; tick++ {
		raw := tapeSeatPayload(t, tick, nil, role.Runtime.Args...)
		if _, _, _, tokens, _, _ := renderForward(raw); tokens > trigger {
			payload = raw
		}
	}
	if payload == nil {
		t.Fatalf("30 reports never pass the trigger %d, so there is no reading to arm it with", trigger)
	}

	socket, methods, _ := fakeDaemon(t)
	seatEnv(t, socket)
	withStdin(t, payload, func() {
		if err := newCtxForwardCmd().RunE(newCtxForwardCmd(), nil); err != nil {
			t.Fatalf("ctx-forward: %v", err)
		}
	})
	if got := waitForMethods(t, methods, 2); !slices.Contains(got, "heartbeat") {
		t.Fatalf("ctx-forward sent %v for the stand-in's payload, want a heartbeat", got)
	}
	beat, ok := lastHeartbeat.Load().(api.HeartbeatRequest)
	if !ok {
		t.Fatal("no heartbeat was decoded")
	}

	store := api.NewStore()
	store.SetContextLimitResolver(daemon.NewContextLimitResolveFunc(usage.NewResolver(usage.DefaultTable())))
	seat := &api.Session{Workspace: "ws", Name: "seat-0", Runtime: api.Runtime{Name: role.Runtime.Image, ContextWindow: window}}
	if err := store.CreateSession(seat); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateSessionHeartbeat(beat); err != nil {
		t.Fatalf("the daemon's store refuses the heartbeat: %v", err)
	}
	got, err := store.GetSession(seat.Key())
	if err != nil {
		t.Fatal(err)
	}
	if got.ContextLimit != window {
		t.Errorf("ContextLimit = %d, want the role's context_window %d", got.ContextLimit, window)
	}
	if got.ContextTokens != beat.ContextTokens || got.ContextTokens <= trigger {
		t.Errorf("ContextTokens = %d (sent %d), want the sent count, above the trigger %d", got.ContextTokens, beat.ContextTokens, trigger)
	}
	if got.ContextAt.IsZero() || time.Since(got.ContextAt) > api.DefaultQuietWindow {
		t.Errorf("ContextAt = %v, want a fresh reading", got.ContextAt)
	}
}

// A tape host copies the seat into a scratch bin that is first on the daemon's
// PATH, and each manifest runs it by name.
func TestTapeSeatRunsByNameFromAScratchBin(t *testing.T) {
	script, err := os.ReadFile(tapeSeatScript)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tape-seat.sh"), script, 0o755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(tapeSeatScript)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("%s is not executable, so a copy made with its mode cannot run by name", tapeSeatScript)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "tape-seat.sh --window 200000 --print-payload 1")
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + bin + ":" + tapeSeatSystemPath}
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("tape-seat.sh does not run by name from a bin on PATH: %v", err)
	}
	if _, _, _, _, _, send := renderForward(out); !send {
		t.Errorf("run by name, the seat prints no payload ctx-forward forwards:\n%s", out)
	}
}

var tapeSeatEndsAfter = regexp.MustCompile(`ends after (\d+)s`)

// With no --lifetime the seat still ends, so a lost one does not run on, but not
// inside a tape. It says which at start.
func TestTapeSeatDefaultLifetimeOutlastsATape(t *testing.T) {
	cmd := tapeSeatCommand(t, t.TempDir(), fakeMarvel(t),
		[]string{"MARVEL_SESSION=crew-worker-g1-0", "MARVEL_WORKSPACE=demo"},
		"--window", "200000", "--interval", "1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		if m := tapeSeatEndsAfter.FindStringSubmatch(lines.Text()); m != nil {
			secs, err := strconv.Atoi(m[1])
			if err != nil || time.Duration(secs)*time.Second < tapeLongest {
				t.Errorf("the default lifetime is %ss, want at least %s", m[1], tapeLongest)
			}
			return
		}
	}
	t.Error("the seat does not say when it ends (\"ends after <n>s\"), so its default lifetime is unchecked")
}

// With no input to read, the seat still reports once per interval, records its
// pid for the E2 kill, and ends at its lifetime so a lost seat does not run on.
func TestTapeSeatReportsEachIntervalAndEnds(t *testing.T) {
	home := t.TempDir()
	path := fakeMarvel(t)
	cmd := tapeSeatCommand(t, home, path,
		[]string{"MARVEL_SESSION=crew-worker-g1-0", "MARVEL_WORKSPACE=demo"},
		"--window", "200000", "--interval", "1", "--lifetime", "3")
	start := time.Now()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the seat did not end cleanly at its 3 second lifetime: %v\n%s", err, out)
	}
	if took := time.Since(start); took > 12*time.Second {
		t.Errorf("the seat ran %s with a 3 second lifetime", took)
	}
	calls, err := os.ReadFile(filepath.Join(home, "marvel-calls"))
	if err != nil {
		t.Fatalf("the seat never called marvel: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if len(lines) < 2 || len(lines) > 5 {
		t.Errorf("%d reports in 3 seconds at a 1 second interval, want 2 to 5 (not none, not a busy loop)", len(lines))
	}
	for _, l := range lines {
		if l != "ctx-forward" {
			t.Errorf("the seat called marvel %q, want ctx-forward only", l)
		}
	}
	payloads, err := filepath.Glob(filepath.Join(home, "payload.*"))
	if err != nil || len(payloads) == 0 {
		t.Fatalf("no payload reached marvel: %v", err)
	}
	raw, err := os.ReadFile(payloads[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, send := renderForward(raw); !send {
		t.Errorf("the payload sent to marvel is not one ctx-forward forwards:\n%s", raw)
	}
	pid, err := os.ReadFile(filepath.Join(home, "seat-pids", "crew-worker-g1-0"))
	if err != nil {
		t.Fatalf("the seat wrote no pid file, so the E2 tape cannot end it by pid: %v", err)
	}
	if got := strings.TrimSpace(string(pid)); got != strconv.Itoa(cmd.Process.Pid) {
		t.Errorf("pid file holds %q, want the seat's own pid %d", got, cmd.Process.Pid)
	}
}

// The pid file is named for the session, so a seat with no name, or one that
// holds a slash, is refused before it writes anything.
func TestTapeSeatRefusesASessionNameThatCannotNameItsPidFile(t *testing.T) {
	for _, tc := range []struct{ name, session string }{
		{"empty", ""},
		{"a key", "demo/crew-worker-g1-0"},
		{"a path out of seat-pids", "../escaped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			cmd := tapeSeatCommand(t, home, fakeMarvel(t),
				[]string{"MARVEL_SESSION=" + tc.session, "MARVEL_WORKSPACE=demo"},
				"--window", "200000", "--interval", "1", "--lifetime", "1")
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "MARVEL_SESSION") {
				t.Errorf("MARVEL_SESSION %q: want a refusal that names it, got err %v:\n%s", tc.session, err, out)
			}
			left, err := os.ReadDir(home)
			if err != nil {
				t.Fatal(err)
			}
			if len(left) != 0 {
				t.Errorf("MARVEL_SESSION %q: the seat wrote %s under HOME", tc.session, left[0].Name())
			}
		})
	}
}

// A successor says whom it replaces, and reads that seat's handoff where there
// is one: M1 after a shift, E2 after a crash with no handoff declared.
func TestTapeSeatSuccessorReadsItsPredecessor(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handoff bool
	}{
		{"with a handoff", true},
		{"with none declared", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			env := []string{"MARVEL_SESSION=crew-worker-g2-0", "MARVEL_WORKSPACE=demo", "MARVEL_PREDECESSOR=demo/crew-worker-g1-0"}
			const first = "next: finish the parser tests"
			if tc.handoff {
				dir := filepath.Join(home, "handoffs")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "crew-worker-g1-0.md"), []byte(first+"\nHANDOFF-COMPLETE\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				env = append(env, "MARVEL_HANDOFF_PATH="+filepath.Join(dir, "crew-worker-g2-0.md"))
			}
			cmd := tapeSeatCommand(t, home, fakeMarvel(t), env, "--window", "200000", "--interval", "1", "--lifetime", "1")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("the successor seat did not run: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), "replaces crew-worker-g1-0") {
				t.Errorf("the successor does not say which seat it replaces:\n%s", out)
			}
			if got := strings.Contains(string(out), first); got != tc.handoff {
				t.Errorf("printed the predecessor's handoff = %v, want %v:\n%s", got, tc.handoff, out)
			}
		})
	}
}
