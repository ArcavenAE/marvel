package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The seat script (scripts/secops-seat.sh, docs/design/secops-demo-reels.md,
// "The seat script") is what every secops seat runs. These tests run it on
// plain pipes, as a tape's seat would see a line typed into its pane, and
// check the two promises the reels lean on: a line shows once, with its
// prefix, and a replacement seat resumes from the journal.

const secopsTag = "monitoring/triager"

// runSecopsSeat starts the seat script on the given stdin, in a scratch
// SECOPS_DIR, and returns what it printed. The script ends at end of input.
func runSecopsSeat(t *testing.T, dir, stdin string) (string, error) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "secops-seat.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script, secopsTag)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"SECOPS_DIR=" + dir,
		"SECOPS_LOG=" + filepath.Join(dir, "handoff.log"),
	}
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return out.String(), err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return out.String(), err
	case <-time.After(10 * time.Second):
		if err := cmd.Process.Kill(); err != nil {
			t.Errorf("the seat script outlived its deadline and could not be killed: %v", err)
		}
		t.Logf("seat script ended after the kill: %v", <-done)
		return out.String(), os.ErrDeadlineExceeded
	}
}

func TestSecopsSeatPrintsOnce(t *testing.T) {
	dir := t.TempDir()
	out, err := runSecopsSeat(t, dir, "alert dock-7 beacon lost\n")
	want := "[" + secopsTag + "] alert dock-7 beacon lost"
	if got := strings.Count(out, "alert dock-7 beacon lost"); got != 1 {
		t.Errorf("an injected line shows %d times, want once; seat output (err %v): %q", got, err, out)
	}
	if !strings.Contains(out, want+"\n") {
		t.Errorf("the line does not show with its prefix %q; seat output (err %v): %q", "["+secopsTag+"] ", err, out)
	}
	if !strings.Contains(out, "["+secopsTag+"] ready\n") {
		t.Errorf("the seat does not print its ready line; seat output (err %v): %q", err, out)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "handoff.log"))
	if got := strings.Count(string(log), "alert dock-7 beacon lost"); got != 1 {
		t.Errorf("SECOPS_LOG holds the line %d times, want once: %q", got, log)
	}
}

func TestSecopsSeatResumes(t *testing.T) {
	dir := t.TempDir()
	journal := filepath.Join(dir, "journal", filepath.FromSlash(secopsTag))
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, []byte("first line\nINC-0042 opened\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runSecopsSeat(t, dir, "")
	want := "[" + secopsTag + "] resuming: INC-0042 opened\n"
	if !strings.Contains(out, want) {
		t.Errorf("a seat started over a journal does not print %q; seat output (err %v): %q", want, err, out)
	}
	if strings.Contains(out, "resuming: first line") {
		t.Errorf("the seat resumed from an earlier journal line, not the last: %q", out)
	}
}

func TestSecopsSeatStartsFreshWithoutJournal(t *testing.T) {
	out, err := runSecopsSeat(t, t.TempDir(), "")
	if strings.Contains(out, "resuming") {
		t.Errorf("a seat with no journal printed a resuming line: %q", out)
	}
	if !strings.Contains(out, "["+secopsTag+"] ready\n") {
		t.Errorf("a fresh seat does not print its ready line; seat output (err %v): %q", err, out)
	}
}

// The journal is what a replacement seat resumes from, so the seat itself must
// write it: TestSecopsSeatResumes writes the journal by hand and cannot see
// that. Here one seat reads a line, and a second seat on the same SECOPS_DIR
// must resume from it, which also holds the slashed journal path.
func TestSecopsSeatJournalsWhatItReads(t *testing.T) {
	dir := t.TempDir()
	out, err := runSecopsSeat(t, dir, "write rule-17\nVULN-114 opened\n")
	if !strings.Contains(out, "] VULN-114 opened\n") {
		t.Fatalf("the first seat did not print its line, so the journal check has no premise; seat output (err %v): %q", err, out)
	}
	out, err = runSecopsSeat(t, dir, "")
	want := "[" + secopsTag + "] resuming: VULN-114 opened\n"
	if !strings.Contains(out, want) {
		t.Errorf("a second seat on the same SECOPS_DIR does not print %q, so the first seat did not journal its last line; seat output (err %v): %q", want, err, out)
	}
}

// secopsEchoProblem says why a seat script does not leave the terminal as it
// found it, or "" when it does. It reads the script text and checks three
// things: stty -echo comes before the read loop, so a typed line shows once;
// an EXIT trap runs stty echo; and a trap on each of HUP, INT and TERM runs
// stty echo too, because a shell that dies on an untrapped signal need not run
// its EXIT trap. It does not run the script or look for a dead branch; the
// TERM case is also run for real in TestSecopsSeatRestoresEchoWhenTerminated.
func secopsEchoProblem(script string) string {
	stty, read, lastTrap, restore := -1, -1, -1, false
	signals := map[string]bool{"HUP": false, "INT": false, "TERM": false}
	for i, line := range strings.Split(script, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		if stty < 0 && strings.Contains(line, "stty -echo") {
			stty = i
		}
		if strings.HasPrefix(line, "trap ") && strings.Contains(line, "stty echo") {
			lastTrap = i
		}
		if strings.HasPrefix(line, "trap ") && strings.Contains(line, "stty echo") && strings.HasSuffix(line, " EXIT") {
			restore = true
		}
		if strings.HasPrefix(line, "trap ") && strings.Contains(line, "stty echo") {
			for _, sig := range []string{"HUP", "INT", "TERM"} {
				if strings.HasSuffix(line, " "+sig) {
					signals[sig] = true
				}
			}
		}
		if read < 0 && (strings.HasPrefix(line, "read ") || strings.Contains(line, "while read") || strings.Contains(line, "while IFS= read")) {
			read = i
		}
	}
	switch {
	case stty < 0:
		return "it never runs stty -echo, so every typed line would show twice in a pane"
	case read < 0:
		return "it has no read of its input to order stty -echo before"
	case stty > read:
		return fmt.Sprintf("it runs stty -echo on line %d, after its read on line %d; echo must be off before the first read", stty+1, read+1)
	case !restore:
		return "it has no EXIT trap that runs stty echo, so a seat that ends leaves its pane with echo off"
	}
	for _, sig := range []string{"HUP", "INT", "TERM"} {
		if !signals[sig] {
			return "it has no trap on " + sig + " that runs stty echo, so a seat ended by " + sig + " can leave its pane with echo off"
		}
	}
	if lastTrap > stty {
		return fmt.Sprintf("it runs stty -echo on line %d, before its trap on line %d; every trap must be set first, or a signal in the gap leaves echo off", stty+1, lastTrap+1)
	}
	return ""
}

// The reels type a line into a seat's pane, and the pane's tty would echo it
// before the seat prints it, so every line would show twice. A real tty needs
// script(1), whose arguments differ between darwin and linux, so this reads the
// script text: portable, and it adds no module. The plain-pipe tests above
// cannot see a missing stty, because a pipe never echoes.
func TestSecopsSeatTurnsEchoOffBeforeReading(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "secops-seat.sh"))
	if err != nil {
		t.Fatalf("scripts/secops-seat.sh cannot be read, so the seat cannot turn echo off: %v", err)
	}
	if msg := secopsEchoProblem(string(data)); msg != "" {
		t.Errorf("scripts/secops-seat.sh: %s", msg)
	}
}

// The echo check must catch each way a seat can leave echo wrong, so it is run
// on the real script with one line changed at a time.
func TestSecopsSeatEchoCheckCatchesBrokenScripts(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "secops-seat.sh"))
	if err != nil {
		t.Fatalf("scripts/secops-seat.sh cannot be read: %v", err)
	}
	script := string(data)
	if msg := secopsEchoProblem(script); msg != "" {
		t.Fatalf("the real script fails the echo check, so the mutations below prove nothing: %s", msg)
	}
	dropLine := func(containing string) string {
		var keep []string
		for _, line := range strings.Split(script, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "#") && strings.Contains(line, containing) {
				continue
			}
			keep = append(keep, line)
		}
		return strings.Join(keep, "\n")
	}
	for name, broken := range map[string]string{
		"the EXIT trap is removed":          dropLine("stty echo"),
		"the TERM trap is removed":          dropLine(" TERM"),
		"the HUP trap is removed":           dropLine(" HUP"),
		"the INT trap is removed":           dropLine(" INT"),
		"stty -echo comes before the traps": strings.Replace(strings.Replace(script, "stty -echo 2>/dev/null || true\n", "", 1), "trap 'stty echo 2>/dev/null || true' EXIT\n", "stty -echo 2>/dev/null || true\ntrap 'stty echo 2>/dev/null || true' EXIT\n", 1),
		"stty -echo is removed":             dropLine("stty -echo"),
		"stty -echo comes after read":       strings.Replace(script, "stty -echo 2>/dev/null || true\n", "", 1) + "\nstty -echo\n",
	} {
		if broken == script {
			t.Errorf("%s: the mutation changed nothing, so the case tests nothing", name)
			continue
		}
		if msg := secopsEchoProblem(broken); msg == "" {
			t.Errorf("echo check passed a script where %s", name)
		}
	}
}

// A seat that cannot write its journal or log must say so and exit nonzero, so
// a replacement seat never resumes from a record that was silently not kept.
func TestSecopsSeatFailsLoudlyWhenItCannotJournal(t *testing.T) {
	dir := t.TempDir()
	// A file where the journal directory belongs makes the mkdir fail.
	if err := os.WriteFile(filepath.Join(dir, "journal"), []byte("not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runSecopsSeat(t, dir, "alert dock-7\n")
	if err == nil {
		t.Errorf("the seat exited 0 although it could not create its journal; seat output: %q", out)
	}
	if strings.Contains(out, "] alert dock-7\n") {
		t.Errorf("the seat went on to print a line it could not journal: %q", out)
	}
}

// A fake stty that records its arguments, so a test can see whether a seat
// turned echo back on without owning a tty.
func secopsFakeStty(t *testing.T) (binDir, record string) {
	t.Helper()
	dir := t.TempDir()
	binDir, record = filepath.Join(dir, "bin"), filepath.Join(dir, "stty.log")
	if err := os.Mkdir(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\necho \"$@\" >> \"" + record + "\"\n"
	if err := os.WriteFile(filepath.Join(binDir, "stty"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return binDir, record
}

// An EXIT trap alone is not enough: POSIX does not require a shell that dies
// on an untrapped signal to run it, and dash does not. marvel ends a pane with
// tmux kill-pane, which sends HUP, and a person may send INT or TERM; the seat
// traps all three. This test sends TERM, and the text check covers the other
// two. The seat runs under each POSIX shell found on the host, with a fake stty
// that records its calls; "echo" after "-echo" is the restore.
func TestSecopsSeatRestoresEchoWhenTerminated(t *testing.T) {
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "secops-seat.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shells := []string{"/bin/sh"}
	for _, name := range []string{"dash"} {
		if p, err := exec.LookPath(name); err == nil {
			shells = append(shells, p)
		}
	}
	for _, shell := range shells {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			binDir, record := secopsFakeStty(t)
			dir := t.TempDir()
			cmd := exec.Command(shell, script, secopsTag)
			cmd.Env = []string{
				"PATH=" + binDir + ":" + os.Getenv("PATH"),
				"HOME=" + dir,
				"SECOPS_DIR=" + dir,
				"SECOPS_LOG=" + filepath.Join(dir, "handoff.log"),
			}
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			ready := make(chan string, 1)
			go func() {
				line, _ := bufio.NewReader(out).ReadString('\n')
				ready <- line
			}()
			defer func() { _ = in.Close() }()
			select {
			case line := <-ready:
				if !strings.Contains(line, "ready") {
					t.Fatalf("the seat did not print its ready line first, so there is no running seat to terminate: %q", line)
				}
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				t.Fatal("the seat never printed its ready line")
			}
			go func() { done <- cmd.Wait() }()
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatalf("cannot send TERM to the seat: %v", err)
			}
			select {
			case err := <-done:
				t.Logf("seat ended on TERM: %v", err)
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				t.Fatal("the seat did not end on TERM")
			}
			calls, _ := os.ReadFile(record)
			lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
			if len(lines) < 2 || lines[0] != "-echo" || lines[len(lines)-1] != "echo" {
				t.Errorf("under %s a seat ended by TERM does not turn echo back on; stty calls, in order: %q", shell, lines)
			}
		})
	}
}
