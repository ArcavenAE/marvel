package api

import "testing"

func refusedBeat(token string) HeartbeatRequest {
	cost, apiMS, version := 2.5, int64(1200), "2.1.319"
	r := NewHeartbeatRequestWithToken(gradedSessionKey, token, 24, "Example")
	r.ContextRefused = true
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

func TestHeartbeatRefusedContextKeepsTotalsAndTheLastReading(t *testing.T) {
	s, tok := windowStore(t)
	good := NewHeartbeatRequestWithToken(gradedSessionKey, tok, 24, "Example")
	good.ContextTokens, good.ContextWindow, good.ContextWindowMatched = 240000, 1000000, ContextWindowAutoCompact
	before := sendBeat(t, s, good)
	// The 500k and 1M pair: the harness read 48 percent of 500k, and the
	// stored reading is the same tokens against the 1M window.
	if before.ContextTokens != 240000 || before.ContextPercent != 24 || before.ContextWindowMatched != ContextWindowAutoCompact {
		t.Fatalf("reading = %d tokens, %v%%, matched %q, want 240000, 24, auto-compact",
			before.ContextTokens, before.ContextPercent, before.ContextWindowMatched)
	}

	got := sendBeat(t, s, refusedBeat(tok))
	if got.ContextTokens != 240000 || got.ContextPercent != 24 || !got.ContextAt.Equal(before.ContextAt) {
		t.Errorf("reading after a refusal = %d, %v, at %v, want the last one unchanged", got.ContextTokens, got.ContextPercent, got.ContextAt)
	}
	if !got.ContextRefusedAt.After(got.ContextAt) {
		t.Errorf("refused at %v is not after the reading at %v", got.ContextRefusedAt, got.ContextAt)
	}
	if got.CostTotalUSD == nil || *got.CostTotalUSD != 2.5 || !got.LastHeartbeat.After(before.LastHeartbeat) {
		t.Errorf("cost, heartbeat = %v, %v, want 2.5 and a later beat", got.CostTotalUSD, got.LastHeartbeat)
	}

	// A payload with no usage classes reads 0 percent. After a refusal that
	// is no reading, and it does not replace the last one.
	zero := NewHeartbeatRequestWithToken(gradedSessionKey, tok, 0, "Example")
	got = sendBeat(t, s, zero)
	if got.ContextPercent != 24 || got.ContextTokens != 240000 {
		t.Errorf("reading after an empty beat = %v%%, %d, want 24%% and 240000", got.ContextPercent, got.ContextTokens)
	}
}

func TestHeartbeatRefusedContextIsNeverStoredAsAReading(t *testing.T) {
	s, tok := windowStore(t)
	got := sendBeat(t, s, refusedBeat(tok))
	if !got.ContextAt.IsZero() || got.ContextPercent != 0 || got.ContextSource != ContextSourceNone {
		t.Errorf("a refused first beat stored a reading: %v%% at %v from %q", got.ContextPercent, got.ContextAt, got.ContextSource)
	}
	if got.ContextRefusedAt.IsZero() || got.CostTotalUSD == nil {
		t.Errorf("refused at %v, cost %v, want both set", got.ContextRefusedAt, got.CostTotalUSD)
	}
}
