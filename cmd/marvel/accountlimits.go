package main

import (
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/runtime/codex"
)

// The senders for the account.limits RPC. A statusline or hook tick carries
// the account's rate-limit windows beside the context figure; they go to their
// own RPC because they belong to the account and not to the session whose hook
// ran. Failure posture is the hooks': best effort, never an error in the pane,
// never a nonzero exit.

// accountPercent returns the percentage to send and whether it is a reading.
// NaN, infinity and negatives are not. A figure above 100 is a limit reached
// and not a scaling trap, and the daemon binds at 100 or more, so it is sent
// as 100 and not lost (marvel#551 review).
func accountPercent(p float64) (float64, bool) {
	if math.IsNaN(p) || math.IsInf(p, 0) || p < 0 {
		return 0, false
	}
	return math.Min(p, 100), true
}

// claudeAccountWindows lifts the usable windows out of a Claude Code statusline
// payload. A window with no percentage, or one out of range, is left out.
func claudeAccountWindows(raw []byte) []api.AccountWindow {
	var p statuslinePayload
	if err := json.Unmarshal(raw, &p); err != nil || p.RateLimits == nil {
		return nil
	}
	var out []api.AccountWindow
	for _, w := range []struct {
		name   string
		window *rateLimitWindow
	}{
		{"five_hour", p.RateLimits.FiveHour},
		{"seven_day", p.RateLimits.SevenDay},
	} {
		if w.window == nil || w.window.UsedPercentage == nil {
			continue
		}
		pct, ok := accountPercent(*w.window.UsedPercentage)
		if !ok {
			continue
		}
		aw := api.AccountWindow{Name: w.name, UsedPercent: &pct, Source: api.SourceStatusline}
		if w.window.ResetsAt.Valid {
			aw.ResetsAt = w.window.ResetsAt.Time
		}
		out = append(out, aw)
	}
	if sw, ok := spendLimitWindow(p.RateLimits.SpendLimit); ok {
		out = append(out, sw)
	}
	return out
}

// spendLimitWindow lifts the gateway's spend limit as a window in dollars. It
// is a reading with a used figure that is a number from zero up. The limit is
// carried when it is positive, and left out otherwise, so a window with no
// limit stands on its used figure. No percentage is derived from the two: a
// dollar window does not bind, gate or alert (director ruling 01M8SN5CPT).
// Binding on spend would be a behavior change with thresholds of its own. The
// period gives a duration, and kind fixed, only when it is a calendar period
// this build knows; any other is left out and not guessed.
func spendLimitWindow(s *spendLimit) (api.AccountWindow, bool) {
	if s == nil || s.UsedUSD == nil {
		return api.AccountWindow{}, false
	}
	used := *s.UsedUSD
	if math.IsNaN(used) || math.IsInf(used, 0) || used < 0 {
		return api.AccountWindow{}, false
	}
	w := api.AccountWindow{Name: "spend_limit", Unit: "usd", Used: &used, Source: api.SourceStatusline}
	if s.LimitUSD != nil {
		if limit := *s.LimitUSD; limit > 0 && !math.IsInf(limit, 0) {
			w.Limit = &limit
		}
	}
	switch s.Period {
	case "day", "week", "month":
		w.Duration, w.Kind = s.Period, api.KindFixed
	}
	return w, true
}

// windowDuration writes a window length given in minutes the way the design
// does: minutes below an hour, hours below a week, days from a week up, and
// only whole units, so 90 minutes stays "90m". Zero or less is no length. In
// these strings "m" always means minutes; a calendar month is the word "month"
// (see spendLimitWindow), never "1m".
func windowDuration(minutes int) string {
	switch {
	case minutes <= 0:
		return ""
	case minutes >= 7*24*60 && minutes%(24*60) == 0:
		return fmt.Sprintf("%dd", minutes/(24*60))
	case minutes%60 == 0:
		return fmt.Sprintf("%dh", minutes/60)
	default:
		return fmt.Sprintf("%dm", minutes)
	}
}

// codexAccountWindows lifts the usable windows out of the rollout a codex hook
// payload points at, with the time codex wrote them. Any failure to read it
// means no windows: the daemon holds what it had. The newest block in a rollout
// can be old (the newest record may carry none), so a record with no parseable
// time sends nothing, and a window already past its reset at now is left out:
// either would be posted as current by every tick that follows.
func codexAccountWindows(raw []byte, now time.Time) ([]api.AccountWindow, time.Time) {
	var p codexHookPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.TranscriptPath == nil || *p.TranscriptPath == "" {
		return nil, time.Time{}
	}
	rl, err := codex.ReadRateLimits(*p.TranscriptPath)
	if err != nil || rl.TS.IsZero() {
		return nil, time.Time{}
	}
	var out []api.AccountWindow
	for _, w := range rl.Windows {
		pct, ok := accountPercent(w.UsedPercent)
		if !ok || (!w.ResetsAt.IsZero() && !w.ResetsAt.After(now)) {
			continue
		}
		aw := api.AccountWindow{Name: w.Name, UsedPercent: &pct, ResetsAt: w.ResetsAt, Source: api.SourceRollout}
		if d := windowDuration(w.Minutes); d != "" {
			// codex documents the length as a rolling window.
			aw.Duration, aw.Kind = d, api.KindRolling
		}
		out = append(out, aw)
	}
	if len(out) == 0 {
		return nil, time.Time{}
	}
	return out, rl.TS
}

// accountLimitsRequest builds the account.limits request for a session. The
// token is the one marvel minted for the session at spawn, which the daemon
// requires: a reading can mark every session of an account limited. It reports
// false when there is nothing to send.
func accountLimitsRequest(workspace, session, token string, windows []api.AccountWindow, observedAt time.Time) (daemonrpc.Request, bool) {
	if len(windows) == 0 {
		return daemonrpc.Request{}, false
	}
	params, err := json.Marshal(api.AccountLimitsRequest{Session: workspace + "/" + session, SessionToken: token, Windows: windows, ObservedAt: observedAt})
	if err != nil {
		return daemonrpc.Request{}, false
	}
	return daemonrpc.Request{Method: "account.limits", Params: params}, true
}

// accountLimitsTimeout bounds the whole exchange: a statusline or hook must
// not hang on a daemon that accepted the connection and never answered.
const accountLimitsTimeout = 3 * time.Second

// sendAccountLimits posts the windows, best effort. observedAt is when the
// harness made the observation: codex's rollout time, or for the statusline
// (which carries none) the time this seat first saw the figure. A zero one is
// read by the daemon as unknown and never displaces a stamped reading.
func sendAccountLimits(socket, workspace, session string, windows []api.AccountWindow, observedAt time.Time) {
	req, ok := accountLimitsRequest(workspace, session, api.HeartbeatTokenFromEnv(), windows, observedAt)
	if !ok {
		return
	}
	// The deadline is set after the dial, so it bounds the exchange and not the
	// connect; connecting to the local socket does not block.
	_, _ = daemonrpc.SendRequestWith(socket, req, daemonrpc.DialOptions{Timeout: accountLimitsTimeout})
}
