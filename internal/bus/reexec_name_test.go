package bus

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/arcavenae/marvel/internal/childproof"
	"github.com/arcavenae/marvel/internal/events"
)

// standInMonitor answers /varz on the supervisor's monitor address as a broker
// called name would.
func standInMonitor(t *testing.T, s *Supervisor, name string) {
	t.Helper()
	addr, err := MonitorAddr(s.mgr.bus.Listen)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"server_name": %q}`, name)
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
}

// After a reexec the first render runs with the broker's pidfile left and no
// child yet. A broker that answers with the cluster's name keeps it in the
// conf; one that answers with another name, or not at all, gets none.
func TestFirstRenderAfterReexecReadsTheBrokersName(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string // "" is no monitor; "domain" is the cluster's name
		want   bool
	}{
		"the cluster's name": {"domain", true},
		// A broker started without a name answers with its own id.
		"another name": {"NAAAA", false},
		"no answer":    {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			s, m, _ := newTestSupervisor(t, "")
			writePidfile(t, s, reapedPid(t))
			switch tc.answer {
			case "":
			case "domain":
				standInMonitor(t, s, m.domain)
			default:
				standInMonitor(t, s, tc.answer)
			}
			if _, err := m.Render(); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(m.ConfPath())
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(b), "server_name: "+m.domain+"\n"); got != tc.want {
				t.Errorf("server_name in the conf = %v, want %v", got, tc.want)
			}
		})
	}
}

// The adopt asks the broker to reload and raises what it read: reloaded,
// refused, or that no answer was read. The broker is adopted either way.
func TestAdoptedBrokersRefusedReloadIsReported(t *testing.T) {
	for name, tc := range map[string]struct {
		line                          string // "" leaves the broker with no log
		reloaded, refused, unanswered int
	}{
		"refused":            {"[ERR] Failed to reload server configuration: config reload not supported for Example", 0, 1, 0},
		"reloaded":           {"[INF] Reloaded server configuration", 1, 0, 0},
		"no answer in a log": {"[INF] Server is ready", 0, 0, 1},
		"no log":             {"", 0, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, ring := newTestSupervisor(t, "")
			quiet(s)
			f := &fakeBroker{t: t}
			p, err := childproof.NewForTest(f.read, func(pid int, sig syscall.Signal) error {
				if sig == syscall.SIGHUP && tc.line != "" {
					appendLine(t, s.logPath, tc.line)
				}
				return f.kill(pid, sig)
			})
			if err != nil {
				t.Fatal(err)
			}
			s.prober = p
			pid := reapedPid(t)
			f.id = brokerIdentity(s, "darwin:100.000000")
			f.id.Pgid = pid
			writePidfile(t, s, pid)
			writeSidecar(t, s, pid, f.id)
			standInListener(t, s)
			var logs lockedBuffer
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })

			if err := s.Start(context.Background()); err != nil {
				t.Fatalf("Start = %v", err)
			}
			t.Cleanup(func() { s.Stop(true) })
			if st := s.Status(); !st.Adopted || !st.Ready || st.PID != pid {
				t.Errorf("status = %+v, want adopted, ready, pid %d", st, pid)
			}
			for kind, want := range map[events.Kind]int{
				events.KindBusReloaded:      tc.reloaded,
				events.KindBusReloadRefused: tc.refused,
				"bus.reload-unanswered":     tc.unanswered,
			} {
				if got := len(eventsOfKind(ring, kind)); got != want {
					t.Errorf("%d %s events, want %d", got, kind, want)
				}
			}
		})
	}
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Error(err)
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Error(err)
		return
	}
	defer func() { _ = f.Close() }()
	if _, err := fmt.Fprintln(f, line); err != nil {
		t.Error(err)
	}
}
