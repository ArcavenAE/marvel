package api

import (
	"testing"
	"time"
)

func refusedBeat(token string, tokens int) HeartbeatRequest {
	cost, apiMS, version := 2.5, int64(1200), "2.1.319"
	pct := 100 * float64(tokens) / 1000000
	r := NewHeartbeatRequestWithToken(gradedSessionKey, token, pct, "Example")
	r.ContextTokens, r.ContextWindow, r.ContextRefused = tokens, 1000000, true
	r.CostTotalUSD, r.APIDurationMS, r.HarnessVersion = &cost, &apiMS, &version
	return r
}

func windowStore(t *testing.T) (*Store, string) {
	t.Helper()
	s := NewStore()
	var rec resolverCall
	s.SetContextLimitResolver(ladderResolver(&rec))
	return s, gradedSession(t, s, 1000000)
}

func sendBeat(t *testing.T, s *Store, r HeartbeatRequest) Session {
	t.Helper()
	if _, err := s.UpdateSessionHeartbeat(r); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	got, err := s.GetSession(gradedSessionKey)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	return got
}

func TestHeartbeatRefusedContextIsStoredInDoubt(t *testing.T) {
	s, tok := windowStore(t)
	// The 500k and 1M pair: the harness read 48 percent of 500k, and the
	// stored reading is the same tokens against the 1M window.
	good := NewHeartbeatRequestWithToken(gradedSessionKey, tok, 24, "Example")
	good.ContextTokens, good.ContextWindow, good.ContextWindowMatched = 240000, 1000000, ContextWindowAutoCompact
	got := sendBeat(t, s, good)
	if got.ContextTokens != 240000 || got.ContextPercent != 24 || got.ContextInDoubt || got.ContextWindowMatched != ContextWindowAutoCompact {
		t.Errorf("reading = %d tokens, %v%%, doubt %v, matched %q, want 240000, 24, false, auto-compact",
			got.ContextTokens, got.ContextPercent, got.ContextInDoubt, got.ContextWindowMatched)
	}

	got = sendBeat(t, s, refusedBeat(tok, 300000))
	if got.ContextTokens != 300000 || got.ContextPercent != 30 || !got.ContextInDoubt {
		t.Errorf("doubted reading = %d, %v%%, doubt %v, want 300000, 30, true", got.ContextTokens, got.ContextPercent, got.ContextInDoubt)
	}

	// A payload with no usage classes reads 0 percent. After a doubted beat
	// that is no reading, and it does not replace the last one.
	cost := 3.5
	zero := NewHeartbeatRequestWithToken(gradedSessionKey, tok, 0, "Example")
	zero.CostTotalUSD = &cost
	got = sendBeat(t, s, zero)
	if got.ContextPercent != 30 || got.ContextTokens != 300000 || !got.ContextInDoubt {
		t.Errorf("reading after an empty beat = %v%%, %d, doubt %v, want 30%%, 300000, true", got.ContextPercent, got.ContextTokens, got.ContextInDoubt)
	}
	if got.CostTotalUSD == nil || *got.CostTotalUSD != 3.5 {
		t.Errorf("cost after an empty beat = %v, want 3.5", got.CostTotalUSD)
	}

	got = sendBeat(t, s, good)
	if got.ContextInDoubt || got.ContextTokens != 240000 || got.ContextPercent != 24 {
		t.Errorf("trusted beat after doubt = %d, %v%%, doubt %v, want 240000, 24, false", got.ContextTokens, got.ContextPercent, got.ContextInDoubt)
	}
	// With nothing in doubt a 0 percent beat is stored as it always was.
	if got = sendBeat(t, s, zero); got.ContextPercent != 0 || got.ContextTokens != 0 {
		t.Errorf("an ordinary empty beat = %v%%, %d, want 0 and 0", got.ContextPercent, got.ContextTokens)
	}
}

func TestHeartbeatRefusedContextWithNoTokensIsNoReading(t *testing.T) {
	s, tok := windowStore(t)
	got := sendBeat(t, s, refusedBeat(tok, 0))
	if !got.ContextAt.IsZero() || got.ContextSource != ContextSourceNone {
		t.Errorf("a doubted beat with no tokens stored a reading: %v%% at %v", got.ContextPercent, got.ContextAt)
	}
	if !got.ContextInDoubt || got.CostTotalUSD == nil || got.LastHeartbeat.IsZero() {
		t.Errorf("doubt %v, cost %v, heartbeat %v, want all set", got.ContextInDoubt, got.CostTotalUSD, got.LastHeartbeat)
	}
}

// Doubt belongs to the refused beat's own feed. A reading the usage accountant
// wrote is not the one in doubt, and a refused beat with no tokens leaves it
// unmarked.
func TestHeartbeatRefusedContextLeavesAnAccountantReadingUnmarked(t *testing.T) {
	s, tok := windowStore(t)
	if err := s.UpdateSession(gradedSessionKey, func(live *Session) error {
		live.ContextSource, live.ContextPercent = ContextSourceAccountant, 30
		live.ContextTokens, live.ContextAt = 300000, time.Now().UTC()
		live.ContextModel = "model-a"
		return nil
	}); err != nil {
		t.Fatalf("store the accountant reading: %v", err)
	}
	got := sendBeat(t, s, refusedBeat(tok, 0))
	if got.ContextInDoubt {
		t.Errorf("the accountant's %v%% reading is marked in doubt", got.ContextPercent)
	}
	if got.ContextModel != "model-a" {
		t.Errorf("model = %q beside tokens measured for model-a", got.ContextModel)
	}
	if got.ContextPercent != 30 || got.ContextTokens != 300000 || got.CostTotalUSD == nil {
		t.Errorf("reading = %v%%, %d, cost %v, want 30%%, 300000 and a cost", got.ContextPercent, got.ContextTokens, got.CostTotalUSD)
	}
}
