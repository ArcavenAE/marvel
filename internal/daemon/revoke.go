package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
)

// revokeRefusal says why this caller may not revoke, "" when it may. A caller
// over the remote path is held to its key's scope; a local one is served only
// when classed outside. A call with no class is refused as unknown.
func revokeRefusal(c caller) string {
	if !c.local || c.seen.class == classOutside {
		return ""
	}
	seen := c.seen
	if seen.class == "" {
		seen = callerClass{class: classUnknown, reason: "no caller record for this call"}
	}
	why := ""
	if seen.reason != "" {
		why = fmt.Sprintf(" (%s)", seen.reason)
	}
	log.Printf("revoke refused: class=%s%s", seen.class, why)
	return fmt.Sprintf("session revoke is refused, the caller is classed %s%s: run it from a plain terminal on the daemon's computer", seen.class, why)
}

// handleSessionRevoke revokes one session's heartbeat token. The answer, the
// event and the log line name the seat and the caller, never a token or a hash.
func (d *Daemon) handleSessionRevoke(params json.RawMessage, c caller) daemonrpc.Response {
	if refusal := revokeRefusal(c); refusal != "" {
		return daemonrpc.Response{Error: refusal}
	}
	var p daemonrpc.SessionRevokeParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}
	by := c.fingerprint
	if by == "" {
		by = "the local socket"
	}
	sess, err := d.sessMgr.RevokeHeartbeatToken(p.SessionKey, by)
	if err != nil {
		if errors.Is(err, api.ErrRevokeNotSaved) {
			log.Printf("session %s: heartbeat token revoked by %s in this daemon, but the record was not saved", p.SessionKey, by)
		}
		return daemonrpc.Response{Error: err.Error()}
	}
	msg := "heartbeat token revoked by " + by
	events.Emit(d.events, events.Event{
		Kind: events.KindHeartbeatRevokeIssued, Severity: events.SeverityWarning,
		Workspace: sess.Workspace, Team: sess.Team, Role: sess.Role, Session: sess.Key(), Message: msg,
	})
	log.Printf("session %s: %s", sess.Key(), msg)
	state := string(sess.State)
	if sess.Ending {
		state = "ending"
	}
	return respond(daemonrpc.SessionRevokeResult{
		State: state, NoReplace: d.teamCtrl.ReplaceRefusal(sess),
		SessionKey: sess.Key(), Team: sess.Workspace + "/" + sess.Team,
		IssuedAt: sess.HeartbeatIssuedAt, Generation: sess.HeartbeatGeneration,
	})
}

// refusalCode is the wire code of a token refusal, "" for any other error.
func refusalCode(err error) string {
	switch {
	case errors.Is(err, api.ErrHeartbeatRevoked):
		return daemonrpc.CodeHeartbeatRevoked
	case errors.Is(err, api.ErrHeartbeatStale):
		return daemonrpc.CodeHeartbeatStale
	case errors.Is(err, api.ErrHeartbeatUnauthorized):
		return daemonrpc.CodeHeartbeatUnauthorized
	}
	return ""
}

// noteUseAfterEnd records an accepted report that presented the token of a
// session which has ended. It records only: the report is accepted as before.
func (d *Daemon) noteUseAfterEnd(sessionKey, token string) {
	sess, err := d.store.GetSession(sessionKey)
	if err != nil || token == "" || sess.HeartbeatTokenHash != api.HashHeartbeatToken(token) {
		return
	}
	switch {
	case sess.Ending:
	case sess.State == api.SessionFailed, sess.State == api.SessionCrashed, sess.State == api.SessionSucceeded:
	default:
		return
	}
	d.emitHeartbeatAuth(events.KindHeartbeatAfterEnd, sessionKey,
		"a token was used after its session ended or while it was ending; the report was accepted")
}

// heartbeatBlock is what describe session says about a session's token.
type heartbeatBlock struct {
	IssuedAt      time.Time `json:"issued_at,omitzero"`
	Generation    int64     `json:"generation,omitempty"`
	Revoked       int       `json:"revoked"`
	LastRevokedAt time.Time `json:"last_revoked_at,omitzero"`
}

// heartbeatBlockOf is the block of a record that has something to say, else nil.
func heartbeatBlockOf(sess api.Session) *heartbeatBlock {
	if sess.HeartbeatIssuedAt.IsZero() && len(sess.HeartbeatRevoked) == 0 {
		return nil
	}
	b := &heartbeatBlock{IssuedAt: sess.HeartbeatIssuedAt, Generation: sess.HeartbeatGeneration, Revoked: len(sess.HeartbeatRevoked)}
	if b.Revoked > 0 {
		b.LastRevokedAt = sess.HeartbeatRevoked[0].RevokedAt
	}
	return b
}
