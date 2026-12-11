package daemon

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

const (
	// accountEventsPeriod is how often the account window events are evaluated:
	// a reset is said within one period of its resets_at.
	accountEventsPeriod = time.Minute
	// accountStaleAfter is the age at which a reading says reading-stale.
	accountStaleAfter = 6 * time.Hour
	// accountEventsFile is the dedupe state, kept beside the readings' series.
	accountEventsFile = "account-events.json"
)

// Window event sources, carried in Event.Reason of an account.window-reset.
const (
	resetSourceTime    = "reset-time"
	resetSourceReading = "reading"
)

// approachLevels are the percentages a window announces approaching, by window.
// The 5-hour window warns at 90 only; every other window at 80, 90 and 95
// (operator ruling R3, 2026-11-23).
func approachLevels(window string) []int {
	if window == "five_hour" {
		return []int{90}
	}
	return []int{80, 90, 95}
}

// windowMemory is what is kept of one window of one account so that each
// crossing is said once, across a daemon restart too.
type windowMemory struct {
	ResetsAt time.Time `json:"resets_at,omitempty"`
	Percent  float64   `json:"percent"`
	// Level is the highest level said for this window: an approach level, or
	// 100 once window-full has been said.
	Level int `json:"level"`
	// ResetSaid is the resets_at for which window-reset has been said.
	ResetSaid time.Time `json:"reset_said,omitempty"`
}

type accountMemory struct {
	Windows map[string]*windowMemory `json:"windows"`
	// StaleFor is the reading time for which reading-stale has been said.
	StaleFor time.Time `json:"stale_for,omitempty"`
}

// accountEvents emits account.window-approaching, -full, -reset and
// account.reading-stale from the readings, once per crossing per window. It
// reads and reports; nothing is paused or refused on it (diagnostic-not-gate).
// Its memory is kept in a file under dir, so a restart does not say a crossing
// again. An empty dir keeps it in memory only.
type accountEvents struct {
	em   events.Emitter
	path string

	mu  sync.Mutex
	mem map[string]*accountMemory
}

func newAccountEvents(em events.Emitter, stateDir string) *accountEvents {
	e := &accountEvents{em: em, mem: map[string]*accountMemory{}}
	if stateDir == "" {
		return e
	}
	e.path = filepath.Join(stateDir, accountEventsFile)
	data, err := os.ReadFile(e.path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("warning: account events memory not read: %v", err)
		}
		return e
	}
	if err := json.Unmarshal(data, &e.mem); err != nil {
		log.Printf("warning: account events memory unreadable, starting empty: %v", err)
		e.mem = map[string]*accountMemory{}
	}
	return e
}

func (e *accountEvents) save() {
	if e.path == "" {
		return
	}
	data, err := json.Marshal(e.mem)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(e.path), 0o755)
	}
	if err == nil {
		tmp := e.path + ".tmp"
		if err = os.WriteFile(tmp, data, 0o600); err == nil {
			err = os.Rename(tmp, e.path)
		}
	}
	if err != nil {
		log.Printf("warning: account events memory not kept: %v", err)
	}
}

func (e *accountEvents) emit(kind events.Kind, sev events.Severity, reason, msg string) {
	events.Emit(e.em, events.Event{Kind: kind, Severity: sev, Reason: reason, Message: msg})
}

// evaluate looks at every account's reading on the daemon's clock.
func (e *accountEvents) evaluate(rd *api.AccountReadings, now time.Time) {
	if e == nil || rd == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	changed := false
	for _, key := range rd.Keys() {
		reading, state := rd.Reading(key, now)
		if state == api.ReadingNone {
			continue
		}
		acct := e.mem[key.String()]
		if acct == nil {
			acct = &accountMemory{Windows: map[string]*windowMemory{}}
			e.mem[key.String()] = acct
		}
		if now.Sub(reading.At) >= accountStaleAfter && !acct.StaleFor.Equal(reading.At) {
			acct.StaleFor, changed = reading.At, true
			e.emit(events.KindAccountReadingStale, events.SeverityWarning, "",
				fmt.Sprintf("account %s: reading is %s old (last at %s)", key, now.Sub(reading.At).Round(time.Minute), reading.At.UTC().Format(time.RFC3339)))
		}
		for _, w := range reading.Windows {
			if e.window(key, acct, w, reading.At, state == api.ReadingFresh, now) {
				changed = true
			}
		}
	}
	if changed {
		e.save()
	}
}

// window evaluates one window and reports whether its memory changed.
func (e *accountEvents) window(key api.AccountKey, acct *accountMemory, w api.AccountWindow, readAt time.Time, fresh bool, now time.Time) (changed bool) {
	mem := acct.Windows[w.Name]
	if mem == nil {
		mem = &windowMemory{ResetsAt: w.ResetsAt}
		acct.Windows[w.Name] = mem
		changed = true
	}
	// A reset time that has come, with a reading taken before it: the window
	// reset though nothing has said so.
	if !w.ResetsAt.IsZero() && !now.Before(w.ResetsAt) && readAt.Before(w.ResetsAt) {
		if !sameWarnWindow(mem.ResetSaid, w.ResetsAt) {
			mem.ResetSaid, changed = w.ResetsAt, true
			e.emit(events.KindAccountWindowReset, events.SeverityInfo, resetSourceTime,
				fmt.Sprintf("account %s: %s window reset at %s", key, w.Name, w.ResetsAt.UTC().Format(time.RFC3339)))
		}
		return changed
	}
	// A reading of a later window than the one held: the held one reset, said
	// here by the reading unless the clock already said it.
	if !w.ResetsAt.IsZero() && !mem.ResetsAt.IsZero() && w.ResetsAt.After(mem.ResetsAt) && !sameWarnWindow(mem.ResetsAt, w.ResetsAt) {
		if !sameWarnWindow(mem.ResetSaid, mem.ResetsAt) {
			e.emit(events.KindAccountWindowReset, events.SeverityInfo, resetSourceReading,
				fmt.Sprintf("account %s: %s window reset, now resets %s", key, w.Name, w.ResetsAt.UTC().Format(time.RFC3339)))
		}
		*mem = windowMemory{ResetsAt: w.ResetsAt}
		changed = true
	}
	if !fresh || w.UsedPercent == nil {
		return changed
	}
	pct := *w.UsedPercent
	if mem.Percent != pct || mem.ResetsAt.IsZero() != w.ResetsAt.IsZero() {
		mem.Percent, mem.ResetsAt, changed = pct, w.ResetsAt, true
	}
	if pct >= 100 {
		if mem.Level < 100 {
			mem.Level, changed = 100, true
			e.emit(events.KindAccountWindowFull, events.SeverityWarning, "",
				fmt.Sprintf("account %s: %s window is full (%.0f%%), resets %s", key, w.Name, pct, resetText(w)))
		}
		return changed
	}
	top := 0
	for _, l := range approachLevels(w.Name) {
		if pct >= float64(l) {
			top = l
		}
	}
	if top > mem.Level {
		mem.Level, changed = top, true
		e.emit(events.KindAccountWindowApproaching, events.SeverityWarning, "",
			fmt.Sprintf("account %s: %s window at %.0f%%, past %d%% of its limit, resets %s", key, w.Name, pct, top, resetText(w)))
	}
	return changed
}

func resetText(w api.AccountWindow) string {
	if w.ResetsAt.IsZero() {
		return "at no reported time"
	}
	return w.ResetsAt.UTC().Format(time.RFC3339)
}

// evaluateAccountEvents runs one evaluation on the daemon's readings.
func (d *Daemon) evaluateAccountEvents(now time.Time) {
	d.accountEvents.evaluate(d.accounts, now)
	d.accountEvents.evaluateSchedules(d.store.ListAccounts(), d.accounts, now)
}

// accountEventsPass is the tick form: it evaluates at most once per period.
func (d *Daemon) accountEventsPass(now time.Time) {
	d.accountEventsMu.Lock()
	due := now.Sub(d.accountEventsLast) >= accountEventsPeriod
	if due {
		d.accountEventsLast = now
	}
	d.accountEventsMu.Unlock()
	if due {
		d.evaluateAccountEvents(now)
	}
}

// resetSourceSchedule is the Event.Reason of an account.window-reset that the
// declared schedule said, with no reading in play.
const resetSourceSchedule = "schedule"

// evaluateSchedules says account.window-reset, source schedule, for each
// declared window whose calendar boundary has passed since it was last looked
// at. The first sight of a window records the latest boundary without saying
// it, so a window never announces a reset that came before marvel knew of it.
// A window whose reading carries its own resets_at says its reset through
// evaluate, so the schedule only records its boundary there, silently.
func (e *accountEvents) evaluateSchedules(declared []api.Account, rd *api.AccountReadings, now time.Time) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	changed := false
	for _, a := range declared {
		key := a.AccountKey()
		var reading api.AccountReading
		if rd != nil {
			reading, _ = rd.Reading(key, now)
		}
		for _, w := range a.Windows {
			_, last, err := api.ScheduledReset(w.Duration, now)
			if err != nil {
				continue
			}
			owned := readingOwns(reading, w.Name)
			acct := e.mem[key.String()]
			if acct == nil {
				acct = &accountMemory{Windows: map[string]*windowMemory{}}
				e.mem[key.String()] = acct
			}
			slot := "schedule:" + w.Name
			mem := acct.Windows[slot]
			if mem == nil {
				acct.Windows[slot] = &windowMemory{ResetSaid: last}
				changed = true
				continue
			}
			if owned {
				// The reading says this window's resets, so the schedule only
				// keeps pace: otherwise a reading that later lapses would make
				// it say a boundary the reading already said.
				if last.After(mem.ResetSaid) {
					mem.ResetSaid, changed = last, true
				}
				continue
			}
			if last.After(mem.ResetSaid) {
				mem.ResetSaid, changed = last, true
				e.emit(events.KindAccountWindowReset, events.SeverityInfo, resetSourceSchedule,
					fmt.Sprintf("account %s (%s): %s window reset at %s by its declared schedule", a.Name, key, w.Name, last.UTC().Format(time.RFC3339)))
			}
		}
	}
	if changed {
		e.save()
	}
}

// readingOwns reports whether the reading holds the window with a reset time of
// its own, which evaluate then follows.
func readingOwns(r api.AccountReading, name string) bool {
	for _, w := range r.Windows {
		if w.Name == name && !w.ResetsAt.IsZero() {
			return true
		}
	}
	return false
}
