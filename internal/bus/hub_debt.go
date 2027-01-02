package bus

// One record of a reload the broker is owed, kept by the hub store. Every
// change that takes an address off the list, or adds one, counts one more, and
// only a reload that was answered settles a count.

import (
	"slices"
	"time"
)

// oweLocked counts one more owed reload. A removal is due at once; additions
// wait for a link that is down. The caller holds h.mu.
func (h *hubStore) oweLocked(removal bool) {
	h.owed++
	if removal {
		h.removal = h.owed
	}
	h.book.Owed = true
}

// count is the reloads owed so far.
func (h *hubStore) count() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.owed
}

// claim reports the count a reload asked for now would settle, when one is due:
// a removal at once, additions with the link down, and after a failure only
// when the pause is over. quiet says that count has been warned about. The
// count is read before the render, so that a later change stays owed.
func (h *hubStore) claim(now time.Time, up bool) (which uint64, quiet, due bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.owed <= h.taken || (up && h.removal <= h.taken) {
		return 0, false, false
	}
	// A new count resets the pause and the warning.
	if h.tried == h.owed && now.Before(h.next) {
		return 0, false, false
	}
	return h.owed, h.warned == h.owed, true
}

// failed records that the broker did not take the count which: the pause before
// the next try doubles, from base up to most. It reports whether to warn.
func (h *hubStore) failed(which uint64, now time.Time, base, most time.Duration) (warn bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tried != which {
		h.tried, h.pause = which, base
	} else {
		h.pause = max(base, min(2*h.pause, most))
	}
	h.next = now.Add(h.pause)
	warn = h.warned != which
	h.warned = which
	return warn
}

// settled takes the broker to have every change up to the count which. One
// owed since stays owed.
func (h *hubStore) settled(which uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.taken = max(h.taken, which)
	if h.taken >= h.owed && h.book.Owed {
		h.book.Owed = false
		h.saveLocked()
	}
}

// dropFarEnds takes off every given address that got too old, link up or not:
// old are those a link runs through, stale the others. Of the far ends this
// round did not prove, those unproven for hubUnprovenRounds rounds are
// returned once.
func (h *hubStore) dropFarEnds(farEnds, proven []string) (old, stale, unproven []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var through []string
	for _, far := range farEnds {
		if host, ok := hubHost(far); ok {
			through = append(through, host)
		}
	}
	for _, host := range h.book.Given {
		switch {
		case !h.aged[host] || slices.Contains(proven, host):
		case slices.Contains(through, host):
			old = append(old, host)
		default:
			stale = append(stale, host)
		}
	}
	for _, host := range through {
		if !slices.Contains(h.book.Given, host) || slices.Contains(proven, host) || h.aged[host] {
			continue
		}
		if h.unproven[host]++; h.unproven[host] == hubUnprovenRounds {
			unproven = append(unproven, host)
		}
	}
	if len(old)+len(stale) > 0 {
		h.book.Given = slices.DeleteFunc(h.book.Given, func(g string) bool { return slices.Contains(old, g) || slices.Contains(stale, g) })
		for _, host := range append(slices.Clone(old), stale...) {
			delete(h.aged, host)
		}
		h.oweLocked(true)
		h.gone = h.owed
		h.saveLocked()
	}
	return old, stale, unproven
}
