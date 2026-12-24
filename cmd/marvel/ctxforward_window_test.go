package main

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// windowPayload is a statusline payload with a 1M model window, the given
// occupancy and the harness's percentage.
func windowPayload(tokens int, pct float64) []byte {
	return []byte(fmt.Sprintf(`{"model":{"display_name":"Example"},"version":"2.1.319",
		"cost":{"total_cost_usd":1.5,"total_api_duration_ms":900},
		"context_window":{"context_window_size":1000000,"used_percentage":%v,
			"current_usage":{"input_tokens":%d,"output_tokens":10,
				"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}`, pct, tokens))
}

func forwardedBeat(t *testing.T, payload []byte) (api.HeartbeatRequest, bool) {
	t.Helper()
	lastHeartbeat = atomic.Value{}
	socket, methods, _ := fakeDaemon(t)
	seatEnv(t, socket)
	withStdin(t, payload, func() {
		if err := newCtxForwardCmd().RunE(newCtxForwardCmd(), nil); err != nil {
			t.Fatalf("hook: %v", err)
		}
	})
	waitForMethods(t, methods, 2)
	hb, ok := lastHeartbeat.Load().(api.HeartbeatRequest)
	return hb, ok
}

func TestCtxForwardAcceptsThePercentageOfEitherWindow(t *testing.T) {
	for _, tc := range []struct {
		name        string
		tokens      int
		harness     float64
		wantPct     float64
		wantMatched string
	}{
		{"compaction window near 5 percent", 26000, 5, 3, api.ContextWindowAutoCompact},
		{"compaction window near 90 percent", 451000, 90, 45, api.ContextWindowAutoCompact},
		{"model window with a compaction window set", 240000, 24, 24, api.ContextWindowModel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_AUTO_COMPACT_WINDOW", "500000")
			hb, ok := forwardedBeat(t, windowPayload(tc.tokens, tc.harness))
			if !ok {
				t.Fatalf("no heartbeat was sent for a percentage that matches a window")
			}
			// Tokens and window stay the measured ones: the smaller window's
			// percentage is never turned into tokens of the larger.
			if hb.ContextTokens != tc.tokens || hb.ContextWindow != 1000000 {
				t.Errorf("tokens, window = %d, %d, want %d, 1000000", hb.ContextTokens, hb.ContextWindow, tc.tokens)
			}
			if hb.ContextPercent != tc.wantPct {
				t.Errorf("percent = %v, want %v (against the model window)", hb.ContextPercent, tc.wantPct)
			}
			if hb.ContextWindowMatched != tc.wantMatched || hb.ContextRefused {
				t.Errorf("matched, refused = %q, %v, want %q, false", hb.ContextWindowMatched, hb.ContextRefused, tc.wantMatched)
			}
		})
	}
}

// A percentage that matches no window still sends cost, API time and version,
// with the context marked refused. A bad or missing compaction window matches
// nothing.
func TestCtxForwardSendsTotalsWhenTheContextIsInDoubt(t *testing.T) {
	for _, env := range []string{"", "abc", "-500000", "0", "2000000", "300000"} {
		t.Run("window="+env, func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_AUTO_COMPACT_WINDOW", env)
			hb, ok := forwardedBeat(t, windowPayload(240000, 48))
			if !ok {
				t.Fatalf("no heartbeat was sent: cost and version were withheld with the context")
			}
			if !hb.ContextRefused || hb.ContextTokens != 0 || hb.ContextWindowMatched != "" {
				t.Errorf("refused, tokens, matched = %v, %d, %q, want true, 0, empty", hb.ContextRefused, hb.ContextTokens, hb.ContextWindowMatched)
			}
			// A daemon that does not know the flag stores this, never 0.
			if hb.ContextPercent != 24 {
				t.Errorf("percent = %v, want marvel's own 24", hb.ContextPercent)
			}
			if hb.CostTotalUSD == nil || *hb.CostTotalUSD != 1.5 || hb.APIDurationMS == nil || *hb.APIDurationMS != 900 {
				t.Errorf("totals = %v, %v, want 1.5 and 900", hb.CostTotalUSD, hb.APIDurationMS)
			}
			if hb.HarnessVersion == nil || *hb.HarnessVersion != "2.1.319" {
				t.Errorf("version = %v, want 2.1.319", hb.HarnessVersion)
			}
		})
	}
}

func TestSessionRowMarksARefusedContext(t *testing.T) {
	now := time.Now().UTC()
	read := api.Session{}
	read.ContextSource, read.ContextPercent, read.ContextAt = api.ContextSourceHeartbeat, 24, now.Add(-time.Minute)

	refused := read
	refused.ContextRefusedAt = now
	if got := newSessionRow(refused, nil).context; got != "?" {
		t.Errorf("context after a refusal = %q, want ?", got)
	}
	never := api.Session{ContextRefusedAt: now}
	if got := newSessionRow(never, nil).context; got != "?" {
		t.Errorf("context never read and refused = %q, want ?", got)
	}
	cleared := read
	cleared.ContextRefusedAt = now.Add(-time.Hour)
	if got := newSessionRow(cleared, nil).context; got != "24%" {
		t.Errorf("context read after a refusal = %q, want 24%%", got)
	}
}
