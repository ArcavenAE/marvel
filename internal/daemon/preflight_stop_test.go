package daemon

import "testing"

// A check runs in its own process group, so one still running when the daemon
// goes would outlive its time limit. A reexec leaves by Detach.
func TestShutdownStopsPreflightChecks(t *testing.T) {
	for name, leave := range map[string]func(*Daemon){"detach and reexec": (*Daemon).Detach, "stop": (*Daemon).Stop} {
		t.Run(name, func(t *testing.T) {
			d := newHandlerDaemon(t)
			stopped := false
			d.sessMgr.PreflightHook = func(call string) { stopped = stopped || call == "stop" }
			leave(d)
			if !stopped {
				t.Error("the daemon left without stopping its pre-flight checks")
			}
		})
	}
}
