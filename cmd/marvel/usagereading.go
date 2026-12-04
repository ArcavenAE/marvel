package main

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The zero-token reader's parsing half (aae-orc-s8wy1, I-690 AL14, slice 1).
// A get_usage control reply costs no model request (finding-marvel-s8ej,
// method b), so it can read a login that no seat is running on. Nothing here
// runs claude, posts a reading or emits an event: the runner, the ingest and
// the account.reading-anomaly event are later slices.

// sourceControlRequest is the AccountWindow.Source of a window read from a
// get_usage control request.
const sourceControlRequest = "control-request"

// resetTolerance is how far two reads of one reset instant may sit apart and
// still be one instant: resets_at jitters by up to a second across reads of one
// window (finding-marvel-s8ej).
const resetTolerance = time.Second

// Why a reading is refused.
const (
	anomalyNotLoggedIn   = "not-logged-in"
	anomalyHomeMismatch  = "home-mismatch"
	anomalyProofMismatch = "proof-mismatch"
	// anomalyNoExpectedHome and anomalyNoDigest refuse a reading whose identity
	// compared nothing: an empty home or digest agrees with another empty one
	// only because neither was read.
	anomalyNoExpectedHome = "no-expected-home"
	anomalyNoDigest       = "no-digest"
)

// usageProof is what one `claude auth status --json` run says about the login
// a reading was taken under: the exact config-home string the harness ran
// with, whether it was logged in, and a digest of the output.
type usageProof struct {
	Home     string
	LoggedIn bool
	Digest   string
}

// readingAnomaly is the account.reading-anomaly a refused reading raises: the
// reason and the two proofs. Slice 1 returns the value; emitting the event is
// a later slice.
type readingAnomaly struct {
	Reason       string
	ExpectedHome string
	Before       usageProof
	After        usageProof
}

// usageWindowBlock is a five_hour or seven_day block. utilization is already
// 0 to 100 here, unlike the statusline's pre-scaled used_percentage.
type usageWindowBlock struct {
	Utilization *float64     `json:"utilization"`
	ResetsAt    resetInstant `json:"resets_at"`
}

type usageExtra struct {
	IsEnabled     bool     `json:"is_enabled"`
	MonthlyLimit  *float64 `json:"monthly_limit"`
	UsedCredits   *float64 `json:"used_credits"`
	Currency      string   `json:"currency"`
	DecimalPlaces *int     `json:"decimal_places"`
}

type usageLimit struct {
	Kind     string       `json:"kind"`
	Percent  *float64     `json:"percent"`
	ResetsAt resetInstant `json:"resets_at"`
	Scope    *struct {
		Model   json.RawMessage `json:"model"`
		Surface json.RawMessage `json:"surface"`
	} `json:"scope"`
}

// windowsFromUsage lifts the windows out of a get_usage reply body. A block of
// an unfamiliar shape costs only its own window, and no reader requires
// seven_day_breakdown or window_started_at: the block dropped out after a reset
// and was back on the next read.
func windowsFromUsage(raw []byte) ([]api.AccountWindow, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("read get_usage reply: %w", err)
	}
	var available bool
	if json.Unmarshal(top["rate_limits_available"], &available) == nil && !available {
		return nil, nil
	}
	var out []api.AccountWindow
	seen := map[string]bool{}
	add := func(w api.AccountWindow) {
		if !seen[w.Name] {
			seen[w.Name] = true
			out = append(out, w)
		}
	}
	for _, b := range []struct{ key, duration string }{{"five_hour", "5h"}, {"seven_day", "7d"}} {
		var blk usageWindowBlock
		if json.Unmarshal(top[b.key], &blk) != nil || blk.Utilization == nil {
			continue
		}
		pct, ok := accountPercent(*blk.Utilization)
		if !ok {
			continue
		}
		add(api.AccountWindow{
			Name: b.key, UsedPercent: &pct, ResetsAt: roundReset(blk.ResetsAt),
			Duration: b.duration, Kind: api.KindRolling, Source: sourceControlRequest,
		})
	}
	var extra usageExtra
	if json.Unmarshal(top["extra_usage"], &extra) == nil {
		if w, ok := monthlySpendWindow(extra); ok {
			add(w)
		}
	}
	var limits []usageLimit
	if json.Unmarshal(top["limits"], &limits) == nil {
		for _, l := range limits {
			if w, ok := scopedLimitWindow(l); ok {
				add(w)
			}
		}
	}
	return out, nil
}

// monthlySpendWindow reads the monthly spend limit as a window in dollars. The
// figures arrive in minor units, scaled by decimal_places. No percentage is
// derived: a dollar window does not bind, gate or alert (director ruling
// 01M8SN5CPT), and the calendar reset comes from the declared schedule.
func monthlySpendWindow(e usageExtra) (api.AccountWindow, bool) {
	if !e.IsEnabled || e.Currency != "USD" || e.UsedCredits == nil || e.DecimalPlaces == nil {
		return api.AccountWindow{}, false
	}
	dp := *e.DecimalPlaces
	if dp < 0 || dp > 6 {
		return api.AccountWindow{}, false
	}
	scale := math.Pow10(dp)
	used := *e.UsedCredits / scale
	if math.IsNaN(used) || math.IsInf(used, 0) || used < 0 {
		return api.AccountWindow{}, false
	}
	w := api.AccountWindow{
		Name: "monthly_spend", Unit: "usd", Kind: api.KindFixed, Duration: "month",
		Used: &used, Source: sourceControlRequest,
	}
	if e.MonthlyLimit != nil {
		if limit := *e.MonthlyLimit / scale; limit > 0 && !math.IsInf(limit, 0) {
			w.Limit = &limit
		}
	}
	return w, true
}

// scopedLimitWindow reads one limits[] entry as its own window, named from its
// kind and its scope (weekly_scoped_fable). Its length is left unknown: an
// empty field is unknown, never a guess.
func scopedLimitWindow(l usageLimit) (api.AccountWindow, bool) {
	if l.Kind == "" || l.Percent == nil {
		return api.AccountWindow{}, false
	}
	pct, ok := accountPercent(*l.Percent)
	if !ok {
		return api.AccountWindow{}, false
	}
	parts := []string{l.Kind}
	if l.Scope != nil {
		parts = append(parts, scopeLabel(l.Scope.Model), scopeLabel(l.Scope.Surface))
	}
	return api.AccountWindow{
		Name: windowSlug(parts), UsedPercent: &pct, ResetsAt: roundReset(l.ResetsAt), Source: sourceControlRequest,
	}, true
}

// scopeLabel reads a scope part that is an object with a display_name, or a
// plain string, and nothing else.
func scopeLabel(raw json.RawMessage) string {
	var obj struct {
		DisplayName string `json:"display_name"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.DisplayName != "" {
		return obj.DisplayName
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// windowSlug joins the non-empty parts as lower-case words split by underscores.
func windowSlug(parts []string) string {
	var words []string
	for _, p := range parts {
		words = append(words, strings.FieldsFunc(strings.ToLower(p), func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9')
		})...)
	}
	return strings.Join(words, "_")
}

// roundReset lands a reset instant on the nearest second, so the jitter of
// reads of one window is not read as a rollover by the series, which compares
// resets with Equal. An unreadable instant stays absent.
func roundReset(r resetInstant) time.Time {
	if !r.Valid {
		return time.Time{}
	}
	return r.Time.Round(time.Second)
}

// resetsAgree reports whether two reset instants are one, within the jitter
// tolerance. A missing instant agrees with nothing.
func resetsAgree(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return false
	}
	d := a.Sub(b)
	if d < 0 {
		d = -d
	}
	return d <= resetTolerance
}

// checkUsageReading returns the windows of a reply only when the login it was
// read under is the one expected: logged in before and after, under the exact
// config-home spelling the login was made under, with the same auth status at
// both ends, none of them empty. Any failure gives one anomaly and stores
// nothing. An unreadable reply is an error, and the proofs are not consulted
// for it.
func checkUsageReading(raw []byte, expectedHome string, before, after usageProof) ([]api.AccountWindow, *readingAnomaly, error) {
	ws, err := windowsFromUsage(raw)
	if err != nil {
		return nil, nil, err
	}
	reason := ""
	switch {
	case !before.LoggedIn || !after.LoggedIn:
		reason = anomalyNotLoggedIn
	case expectedHome == "":
		reason = anomalyNoExpectedHome
	case before.Home != expectedHome || after.Home != expectedHome:
		reason = anomalyHomeMismatch
	case before.Digest == "" || after.Digest == "":
		reason = anomalyNoDigest
	case before.Digest != after.Digest:
		reason = anomalyProofMismatch
	}
	if reason != "" {
		return nil, &readingAnomaly{Reason: reason, ExpectedHome: expectedHome, Before: before, After: after}, nil
	}
	return ws, nil, nil
}
