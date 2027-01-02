package session

import (
	"errors"
	"strings"
	"testing"
)

// unreadDriver is the start driver whose pane pid cannot be read a second time.
type unreadDriver struct{ *startDriver }

func (unreadDriver) PanePID(string) (int, error) { return 0, errors.New("pane pid not read") }

// A start already saved for the pid stands when the second read fails: a match
// needs the pid and the start together. The log says it was kept.
func TestAdoptionKeepsASavedStartWhenTheSecondReadFails(t *testing.T) {
	mgr, d, store := startManager(t)
	got := created(t, mgr, store, startSession())
	setStart(t, store, got.Key(), "saved")
	mgr.driver = unreadDriver{d}
	logs := captureLog(t)

	if _, _, err := mgr.AdoptOrLeave(); err != nil {
		t.Fatal(err)
	}

	if s := stored(t, store, got.Key()); s.PanePIDStart != "saved" {
		t.Errorf("PanePIDStart = %q, want the saved one kept", s.PanePIDStart)
	}
	if !strings.Contains(logs.String(), got.Key()+": saved pane start kept") {
		t.Errorf("no line says the saved start was kept")
	}
}

// A pid read back differently drops the saved start, and says so.
func TestAdoptionSaysItDroppedAStartForAChangedPID(t *testing.T) {
	mgr, d, store := startManager(t)
	got := created(t, mgr, store, startSession())
	setStart(t, store, got.Key(), "saved")
	d.moveFrom = d.reads + 1
	logs := captureLog(t)

	if _, _, err := mgr.AdoptOrLeave(); err != nil {
		t.Fatal(err)
	}

	if s := stored(t, store, got.Key()); s.PanePIDStart != "" {
		t.Errorf("PanePIDStart = %q, want it dropped", s.PanePIDStart)
	}
	if !strings.Contains(logs.String(), got.Key()+": saved pane start dropped") {
		t.Errorf("no line says the saved start was dropped")
	}
}
