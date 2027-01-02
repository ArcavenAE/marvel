package api

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/seatenv"
)

// HeartbeatTokenEnv is the environment variable adapters inject the
// session's heartbeat token into. It is defined in internal/seatenv, which the
// tmux driver imports without importing this package; the name stays here for
// the callers that already use api.HeartbeatTokenEnv.
const HeartbeatTokenEnv = seatenv.HeartbeatTokenEnv

// HeartbeatTokenFileEnv names a file holding the session's heartbeat token. A
// launch sets it in place of HeartbeatTokenEnv for a harness that may publish
// its own environment (finding-033 section 7b). The path alone confers
// nothing to a reader of the environment who cannot read the file.
const HeartbeatTokenFileEnv = "MARVEL_HEARTBEAT_TOKEN_FILE"

// HeartbeatTokenFromEnv returns the session's heartbeat token: the contents of
// the file HeartbeatTokenFileEnv names when it is set, otherwise the variable.
// A launch sets one delivery or the other, so both set means a stale variable
// inherited from a parent, and the file marvel wrote for this seat wins. A
// named file that cannot be read gives an empty token, never the variable,
// which the daemon treats as no token presented. Every forwarder reads
// through it, so none can honor one delivery and miss the other.
func HeartbeatTokenFromEnv() string {
	return HeartbeatTokenFrom(os.Getenv)
}

// HeartbeatTokenFrom is HeartbeatTokenFromEnv over an environment lookup, for
// a caller that carries its own environment and must not read the process's.
func HeartbeatTokenFrom(getenv func(string) string) string {
	path := getenv(HeartbeatTokenFileEnv)
	if path == "" {
		return getenv(HeartbeatTokenEnv)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(b), "\r\n")
}

// ErrHeartbeatUnauthorized is returned when a heartbeat presents no token
// or the wrong one for the session it claims.
var ErrHeartbeatUnauthorized = errors.New("heartbeat token does not match the session it claims")

// HeartbeatAuth reports how a heartbeat was admitted. The daemon renders
// it as an event so the unbound case is audible rather than assumed.
type HeartbeatAuth string

const (
	// HeartbeatAuthToken is a heartbeat that presented the token minted
	// for the session it claims.
	HeartbeatAuthToken HeartbeatAuth = "token"
	// HeartbeatAuthUnbound is a heartbeat admitted against a session
	// record carrying no token hash. Only records written before the
	// token existed are in that state, so the exemption drains as those
	// sessions end; a session this daemon spawned always carries one.
	HeartbeatAuthUnbound HeartbeatAuth = "unbound"
)

// NewHeartbeatToken mints a 256-bit token, hex-encoded, and returns it
// with its digest. Minted once per session at spawn.
func NewHeartbeatToken() (token, hash string, err error) {
	var b [32]byte
	if _, rerr := rand.Read(b[:]); rerr != nil {
		return "", "", fmt.Errorf("mint heartbeat token: %w", rerr)
	}
	token = hex.EncodeToString(b[:])
	return token, HashHeartbeatToken(token), nil
}

// HashHeartbeatToken returns the hex-encoded SHA-256 of a token. The
// empty token has no hash: an absent secret must not acquire a digest a
// caller could then match against.
func HashHeartbeatToken(token string) string {
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// refusedToken names why a token that is not the session's was refused: none
// presented, one that was revoked, or one the record does not know. Every
// revoked hash is compared, with no early exit.
func refusedToken(sess *Session, token string) error {
	presented := HashHeartbeatToken(token)
	if presented == "" {
		return ErrHeartbeatUnauthorized
	}
	err := ErrHeartbeatStale
	for _, old := range sess.HeartbeatRevoked {
		if subtle.ConstantTimeCompare([]byte(presented), []byte(old.Hash)) == 1 {
			err = ErrHeartbeatRevoked
		}
	}
	return err
}

// authenticateHeartbeat checks a presented token against a session's
// stored hash. Callers hold the store lock.
func authenticateHeartbeat(sess *Session, token string) (HeartbeatAuth, error) {
	if sess.HeartbeatTokenHash == "" {
		// The one deliberate fail-open, and it is bounded rather than a
		// policy: a record with no hash was written by a binary that
		// minted no token, so its agent has no token to present and
		// refusing would restart a live fleet on upgrade. Every session
		// spawned from here on carries a hash, so the exemption cannot
		// widen, and the daemon emits heartbeat.unbound each time it
		// applies.
		return HeartbeatAuthUnbound, nil
	}
	presented := HashHeartbeatToken(token)
	if subtle.ConstantTimeCompare([]byte(presented), []byte(sess.HeartbeatTokenHash)) != 1 {
		return "", refusedToken(sess, token)
	}
	return HeartbeatAuthToken, nil
}

// BusBeatSourceDirectorShim is the source a director shim names on a bus.beat.
const BusBeatSourceDirectorShim = "director-shim"

// BusBeatRequest is the bus.beat RPC's wire shape. The director shim sends one
// per tick after its presence write reached the bus. It carries no context
// reading, so the RPC cannot move CTX% or LastHeartbeat. SessionKey and
// SessionToken mean what they mean on HeartbeatRequest, and the token is
// checked the same way. The director side builds the same JSON without
// importing this package; a fixture pinned in both repos keeps the two equal.
type BusBeatRequest struct {
	SessionKey   string `json:"session_key"`
	SessionToken string `json:"session_token,omitempty"`
	Source       string `json:"source,omitempty"`
	// Refused and Cause mark the one final beat of a shim that is leaving on a
	// refused credential (director#837). Cause is one of the two fixed codes
	// below; anything else is refused and stored nowhere.
	Refused bool   `json:"refused,omitempty"`
	Cause   string `json:"cause,omitempty"`
}

// The two causes of a final beat. The probe's dial was accepted, so the
// repaired credential would connect and marvel may shift the seat; or the
// shim's 5 minute bound ended with the credential still refused, which marvel
// only reports.
const (
	BusBeatCauseRepaired = "credential-repaired"
	BusBeatCauseRefused  = "credential-refused"
)

// ErrBusBeatCause is the refusal of a final beat whose cause is not one of the
// two codes.
var ErrBusBeatCause = errors.New("bus beat cause is not a known code")

// HeartbeatRequest is the heartbeat RPC's wire shape, shared by every
// producer and by the daemon that consumes it. One type rather than a
// map literal per forwarder, so a field rename is a compile error at all
// of them instead of a missing key at runtime.
//
// It exists because the map-literal version failed exactly that way.
// PR #168 added SessionToken and updated the two forwarders it could see;
// PR #170 added a third in the same night, built against the base before
// the field existed. Nothing failed to compile, both suites passed, and
// codex context pressure was dead on the merge commit. See
// finding-023.
type HeartbeatRequest struct {
	SessionKey string `json:"session_key"`
	// SessionToken is the secret marvel minted for this session at spawn
	// and injected into its environment as MARVEL_HEARTBEAT_TOKEN. It is
	// what binds the reading below to the session named above; the key
	// alone is public, guessable from `marvel get sessions`, and every
	// agent on the host can reach this socket.
	SessionToken   string  `json:"session_token,omitempty"`
	ContextPercent float64 `json:"context_percent"`
	// Model is the model as the reporter names it, "" when the reporter
	// does not know (the simulator). The statusline feed sends the
	// harness's display name.
	Model string `json:"model,omitempty"`
	// ContextTokens is the NUMERATOR: the occupancy the harness measured,
	// in tokens, 0 when the producer ships only a percentage. A producer
	// that ships it turns this RPC from a bare percentage into a graded
	// reading — see the pair with ContextWindow below and aae-orc-38yr.
	//
	// It is the harness's own occupancy figure (input + cache classes,
	// output excluded, mirroring the harness's own arithmetic), NOT
	// re-derived here. Zero is "not reported", never "empty context".
	ContextTokens int `json:"context_tokens,omitempty"`
	// ContextWindow is the DENOMINATOR: the window the harness declared on
	// its cooperative feed, 0 when the payload declared none. When it
	// arrives WITH a numerator, UpdateSessionHeartbeat routes it and the
	// session's manifest limit through usage.Resolve as a usage.LimitFromFeed
	// rung (below an operator's manifest override, above the shipped table),
	// and derives the percentage against the window that resolves.
	//
	// A numerator is required: a window with no ContextTokens is left
	// unconsumed (the reading stays percentage-only), because there is
	// nothing to divide by it. Paired with ContextTokens it lets a consumer
	// DERIVE the percentage against the denominator marvel trusts, rather
	// than accept a bare figure the harness computed against its own window.
	// It was the producer half of a seam whose consumer did not exist
	// (finding-023); aae-orc-38yr built the consumer.
	ContextWindow int `json:"context_window,omitempty"`
	// CostTotalUSD and APIDurationMS are the harness's running totals for the
	// session, as the statusline feed reports them: the dollar cost so far and
	// the time spent in API calls so far. Nil is "the payload declared none",
	// never a declared zero, so a feed that omits them leaves what the session
	// already holds. They are totals, not per-beat increments, and not tokens.
	CostTotalUSD  *float64 `json:"cost_total_usd,omitempty"`
	APIDurationMS *int64   `json:"api_duration_ms,omitempty"`
	// OutputTokens is the harness's cumulative output-token count for the
	// session, as a producer that reads it from the harness's own record
	// reports it (the codex hook, from the rollout). It is stored as the
	// session's SpendOut, which the TOUT cell reads, unless the usage
	// accountant has already metered the seat. Nil is "the payload
	// declared none", never a declared zero: a beat without it leaves what
	// the session already holds.
	OutputTokens *int `json:"output_tokens,omitempty"`
	// HarnessVersion is the harness build the reporter names, as the
	// statusline feed carries it. Nil is "the payload declared none": a beat
	// without it leaves the held value and its observed_at as they were. A
	// value outside HarnessVersionPattern is dropped by the store whoever sent
	// it. It is seat-reported, so a reader treats it as a claim, not a probe.
	HarnessVersion *string `json:"harness_version,omitempty"`
	// ContextRefused says the producer doubts its context figure: the harness's
	// percentage matched no window it could check. The tokens, window and the
	// rest of the beat stand. ContextPercent is then the producer's own
	// recompute, so a daemon older than this field never stores 0% for it.
	ContextRefused bool `json:"context_refused,omitempty"`
	// ContextWindowMatched names the window the harness's percentage agreed
	// with, "" when nothing was checked.
	ContextWindowMatched string `json:"context_window_matched,omitempty"`
}

// The windows a harness percentage can be checked against.
const (
	ContextWindowModel       = "model"
	ContextWindowAutoCompact = "auto-compact"
)

// HarnessVersionPattern is the shape a forwarded harness version must have: a
// bare x.y.z of ASCII digits. A pre-release suffix, a leading v, a missing
// part or surrounding space does not match, so the register never shows a
// version it could not compare (register row R7).
var HarnessVersionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// ValidHarnessVersion reports whether v matches HarnessVersionPattern.
func ValidHarnessVersion(v string) bool { return HarnessVersionPattern.MatchString(v) }

// NewHeartbeatRequest builds a heartbeat, reading the session token from
// the environment marvel constructed at spawn.
//
// The token is deliberately NOT a parameter. Every forwarder gets it from
// the same variable, and a parameter is a thing a fourth forwarder can
// forget to pass; there is nothing here to omit. Tests and any caller
// holding a token by other means use NewHeartbeatRequestWithToken.
func NewHeartbeatRequest(sessionKey string, contextPercent float64, model string) HeartbeatRequest {
	return NewHeartbeatRequestWithToken(sessionKey, HeartbeatTokenFromEnv(), contextPercent, model)
}

// NewHeartbeatRequestWithToken is NewHeartbeatRequest with the token
// supplied rather than read from the environment.
//
// An empty token is passed through as an empty field rather than being
// rejected: a session spawned before tokens existed has none to present,
// and authenticateHeartbeat admits that case and says so on the event
// ring. Sending a placeholder instead would hash to a value matching no
// record and convert that documented fail-open into a refusal.
func NewHeartbeatRequestWithToken(sessionKey, token string, contextPercent float64, model string) HeartbeatRequest {
	return HeartbeatRequest{
		SessionKey:     sessionKey,
		SessionToken:   token,
		ContextPercent: contextPercent,
		Model:          model,
	}
}

// MaxRevokedTokens caps the revoked hashes a session record keeps.
const MaxRevokedTokens = 8

// RevokedToken is one token an operator revoked. Only its hash is kept.
type RevokedToken struct {
	Hash      string
	RevokedAt time.Time
	By        string
}

// ErrHeartbeatRevoked and ErrHeartbeatStale tell a refused holder why. Both
// are still ErrHeartbeatUnauthorized to a caller that does not ask further.
var (
	ErrHeartbeatRevoked = fmt.Errorf("heartbeat token was revoked: %w", ErrHeartbeatUnauthorized)
	ErrHeartbeatStale   = fmt.Errorf("heartbeat token is stale: %w", ErrHeartbeatUnauthorized)
)

// ErrRevokeNotSaved is a revoke that holds in this daemon and is not in the
// durable record, so a restart would accept the old token again.
var ErrRevokeNotSaved = errors.New("the token is revoked in this daemon but the record was not saved, so a restart would accept it again; run the revoke again")

// ErrSessionReplaced is a revoke that found another launch under the key it
// read. Nothing is changed.
var ErrSessionReplaced = errors.New("nothing was changed: the session was replaced, so look again before revoking")

// RevokeHeartbeatToken replaces a session's token hash with newHash and keeps
// the old one as revoked, newest first, at most MaxRevokedTokens of them. A
// hash an earlier revoke put there is not kept, since nothing was given its
// token. It applies to the launch in seen, by launch id and creation time. The
// plaintext the daemon held is dropped. An empty newHash is refused, because a
// record with no hash admits any caller.
func (s *Store) RevokeHeartbeatToken(seen Session, newHash, by string) (Session, error) {
	key := seen.Key()
	if newHash == "" {
		return Session{}, fmt.Errorf("session %s: a revoke needs a new token hash", key)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[key]
	if !ok {
		return Session{}, fmt.Errorf("session %s: %w", key, ErrNotFound)
	}
	if sess.LaunchID != seen.LaunchID || !sess.CreatedAt.Equal(seen.CreatedAt) {
		return Session{}, fmt.Errorf("session %s: %w", key, ErrSessionReplaced)
	}
	now := time.Now().UTC()
	if sess.HeartbeatTokenHash != "" && !sess.HeartbeatUnheld {
		revoked := append([]RevokedToken{{Hash: sess.HeartbeatTokenHash, RevokedAt: now, By: by}}, sess.HeartbeatRevoked...)
		sess.HeartbeatRevoked = revoked[:min(len(revoked), MaxRevokedTokens)]
	}
	sess.HeartbeatToken, sess.HeartbeatTokenHash, sess.HeartbeatUnheld = "", newHash, true
	sess.HeartbeatIssuedAt, sess.HeartbeatGeneration = now, sess.Generation
	if err := s.persistPut(bucketSessions, sess.Key(), sess); err != nil {
		return Session{}, fmt.Errorf("session %s: %w: %w", key, ErrRevokeNotSaved, err)
	}
	return cloneSession(sess), nil
}
