package config

import "testing"

// watcher.mode is off or report, and report when unset. A word that is neither
// is an error that still reads report, so a typo never turns the watcher off.
func TestWatcherModeDefaultsToReport(t *testing.T) {
	for _, c := range []struct {
		cfg     *Config
		want    string
		wantErr bool
	}{
		{nil, "report", false},
		{&Config{}, "report", false},
		{&Config{Watcher: Watcher{Mode: "report"}}, "report", false},
		{&Config{Watcher: Watcher{Mode: "off"}}, "off", false},
		{&Config{Watcher: Watcher{Mode: "of"}}, "report", true},
	} {
		got, err := c.cfg.WatcherMode()
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("WatcherMode(%+v) = %q, %v; want %q, error %v", c.cfg, got, err, c.want, c.wantErr)
		}
	}
}
