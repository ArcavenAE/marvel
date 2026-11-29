package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/session"
)

// I-872 S4: a no-token refusal for a by-file seat names its cause, from an
// lstat of the recorded token path, and the cause is carried on the session
// record. These tests drive the heartbeat and account.limits handlers on a
// daemon with no tmux, and no test opens or hashes a secret file.

func refusalDaemon() *Daemon {
	return &Daemon{
		store:   api.NewStore(),
		events:  events.NewRing(events.DefaultCapacity),
		orphans: newOrphanRegistry(),
		// A zero manager has no bus, which is all handleDaemonStatus asks of it.
		sessMgr: &session.Manager{},
	}
}

// fileSeat stores a running seat that launched by file: its record names the
// token path, and carries the hash a presented token is checked against.
func fileSeat(t *testing.T, d *Daemon, name, tokenPath string) (key, token string) {
	t.Helper()
	tok, hash, err := api.NewHeartbeatToken()
	if err != nil {
		t.Fatalf("mint token: %v", err)
	}
	sess := &api.Session{
		Name: name, Workspace: "ws", Team: "squad", Role: "worker",
		Runtime:            api.Runtime{Name: "simulator", Command: "simulator"},
		State:              api.SessionRunning,
		CreatedAt:          time.Now().UTC(),
		HeartbeatToken:     tok,
		HeartbeatTokenHash: hash,
		TokenPath:          tokenPath,
	}
	if err := d.store.CreateSession(sess); err != nil {
		t.Fatalf("create session %s: %v", name, err)
	}
	return sess.Key(), tok
}

func refusedBeat(t *testing.T, d *Daemon, key string) {
	t.Helper()
	resp := d.handleHeartbeat(mustMarshal(t, heartbeatParams{SessionKey: key, ContextPercent: 10}))
	if resp.Error == "" {
		t.Fatal("a heartbeat with no token was accepted, want it refused")
	}
}

func storedSession(t *testing.T, d *Daemon, key string) api.Session {
	t.Helper()
	sess, err := d.store.GetSession(key)
	if err != nil {
		t.Fatalf("get session %s: %v", key, err)
	}
	return sess
}

func ofKind(d *Daemon, kind events.Kind) []events.Event {
	var out []events.Event
	for _, ev := range d.events.Snapshot(events.Filter{}, 0) {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

func writeTestFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func lstatOf(t *testing.T, path string) api.FileStat {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	fp, ok := api.FingerprintOf(fi)
	if !ok {
		t.Fatalf("no stat record for %s", path)
	}
	return fp
}

func TestANoTokenRefusalForAMissingFileNamesTheFile(t *testing.T) {
	d := refusalDaemon()
	path := filepath.Join(t.TempDir(), "0123456789abcdef0123456789abcdef")
	key, _ := fileSeat(t, d, "agent-0", path)

	refusedBeat(t, d, key)

	got := storedSession(t, d, key)
	if got.RefusedCause != "token-file-missing" {
		t.Errorf("RefusedCause = %q, want token-file-missing (the directory is there, the file is not)", got.RefusedCause)
	}
	refusals := ofKind(d, events.KindHeartbeatRefused)
	if len(refusals) != 1 {
		t.Fatalf("heartbeat.refused events = %d, want 1", len(refusals))
	}
	if !strings.Contains(refusals[0].Message, "token-file-missing") || !strings.Contains(refusals[0].Message, path) {
		t.Errorf("refusal notice %q does not name the cause and the file %s", refusals[0].Message, path)
	}
	// The message names the file and never the token (design section 7).
	sess := storedSession(t, d, key)
	for _, secret := range []string{sess.HeartbeatToken, sess.HeartbeatTokenHash} {
		if secret == "" {
			t.Fatal("the seat has no token or hash to check the message against")
		}
		for _, ev := range d.events.Snapshot(events.Filter{}, 0) {
			if strings.Contains(ev.Message, secret) {
				t.Errorf("event %s carries the token or its hash: %q", ev.Kind, ev.Message)
			}
		}
	}
}

func TestANoTokenRefusalWithNoDirIsTokenDirMissing(t *testing.T) {
	d := refusalDaemon()
	path := filepath.Join(t.TempDir(), "gone", "0123456789abcdef0123456789abcdef")
	key, _ := fileSeat(t, d, "agent-0", path)

	refusedBeat(t, d, key)

	if got := storedSession(t, d, key).RefusedCause; got != "token-dir-missing" {
		t.Errorf("RefusedCause = %q, want token-dir-missing (the directory itself is gone)", got)
	}
}

func TestANoTokenRefusalWithAReplacedFileIsTokenFileReplaced(t *testing.T) {
	d := refusalDaemon()
	dir := t.TempDir()
	path := filepath.Join(dir, "0123456789abcdef0123456789abcdef")
	writeTestFile(t, path)
	key, _ := fileSeat(t, d, "agent-0", path)
	written := lstatOf(t, path)
	if err := d.store.UpdateSession(key, func(s *api.Session) error {
		s.TokenFileStat = written
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Another writer puts a new file at the path: a new inode, same name.
	other := filepath.Join(dir, "other")
	writeTestFile(t, other)
	if err := os.Rename(other, path); err != nil {
		t.Fatalf("replace: %v", err)
	}

	refusedBeat(t, d, key)

	if got := storedSession(t, d, key).RefusedCause; got != "token-file-replaced" {
		t.Errorf("RefusedCause = %q, want token-file-replaced (the fingerprint S2 recorded no longer matches)", got)
	}
}

func TestTokenFilePresentIsRecordedAsAnOrphanSighting(t *testing.T) {
	d := refusalDaemon()
	path := filepath.Join(t.TempDir(), "0123456789abcdef0123456789abcdef")
	writeTestFile(t, path)
	key, _ := fileSeat(t, d, "agent-0", path)
	if err := d.store.UpdateSession(key, func(s *api.Session) error {
		s.TokenFileStat = lstatOf(t, path)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	refusedBeat(t, d, key)

	// The notice names the cause; the seat's own record is left alone, because
	// the sender is likely an orphan and the live seat is fine (director, I-872 S4).
	if got := storedSession(t, d, key); got.RefusedCause != "" || got.RefusedCount != 0 || !got.RefusedSince.IsZero() {
		t.Errorf("a token-file-present refusal set the seat's record: cause %q count %d since %v, want it left alone", got.RefusedCause, got.RefusedCount, got.RefusedSince)
	}
	if notices := ofKind(d, events.KindHeartbeatRefused); len(notices) != 1 || !strings.Contains(notices[0].Message, "token-file-present") {
		t.Errorf("notices = %+v, want one that names token-file-present", notices)
	}
	if n := len(ofKind(d, events.KindHeartbeatRefusalOnset)); n != 0 {
		t.Errorf("onset events = %d, want none for token-file-present", n)
	}
	recs := d.orphanRecords()
	if len(recs) != 1 || recs[0].SessionKey != key {
		t.Fatalf("orphan records = %+v, want one sighting for %s", recs, key)
	}
}

func TestAnAccountLimitsRefusalIsClassifiedToo(t *testing.T) {
	d := refusalDaemon()
	path := filepath.Join(t.TempDir(), "0123456789abcdef0123456789abcdef")
	key, _ := fileSeat(t, d, "agent-0", path)
	req := api.AccountLimitsRequest{
		Session: key,
		Windows: []api.AccountWindow{{Name: "seven_day", UsedPercent: new(float64)}},
	}

	if resp := d.recordAccountLimits(req, time.Now().UTC()); resp.Error == "" {
		t.Fatal("an account.limits report with no token was accepted")
	}

	got := storedSession(t, d, key)
	if got.RefusedCause != "token-file-missing" || got.RefusedCount != 1 {
		t.Errorf("after one account.limits refusal: cause %q count %d, want token-file-missing and 1", got.RefusedCause, got.RefusedCount)
	}
}

// The notice is throttled to one a minute, and the count is the number of
// refusals, so five in a row read as five on the record and one on the ring.
func TestRefusedCountIncludesThrottledRefusals(t *testing.T) {
	d := refusalDaemon()
	path := filepath.Join(t.TempDir(), "0123456789abcdef0123456789abcdef")
	key, _ := fileSeat(t, d, "agent-0", path)

	for range 5 {
		refusedBeat(t, d, key)
	}

	if n := len(ofKind(d, events.KindHeartbeatRefused)); n != 1 {
		t.Errorf("heartbeat.refused events = %d, want 1 (throttled)", n)
	}
	got := storedSession(t, d, key)
	if got.RefusedCount != 5 {
		t.Errorf("RefusedCount = %d, want 5 (every refusal counts, throttled or not)", got.RefusedCount)
	}
	if got.RefusedSince.IsZero() {
		t.Error("RefusedSince is zero, want the time of the first refusal")
	}
}

func TestRefusalOnsetAndClearEventsAreNotThrottled(t *testing.T) {
	d := refusalDaemon()
	path := filepath.Join(t.TempDir(), "0123456789abcdef0123456789abcdef")
	key, token := fileSeat(t, d, "agent-0", path)

	refusedBeat(t, d, key)
	if resp := d.handleHeartbeat(mustMarshal(t, heartbeatParams{SessionKey: key, SessionToken: token, ContextPercent: 10})); resp.Error != "" {
		t.Fatalf("a heartbeat with the right token was refused: %s", resp.Error)
	}
	cleared := storedSession(t, d, key)
	if cleared.RefusedCause != "" || cleared.RefusedCount != 0 || !cleared.RefusedSince.IsZero() {
		t.Errorf("after an accepted beat: cause %q count %d since %v, want all cleared", cleared.RefusedCause, cleared.RefusedCount, cleared.RefusedSince)
	}
	// A second refusal inside the notice window is a new onset all the same.
	refusedBeat(t, d, key)

	if n := len(ofKind(d, events.KindHeartbeatRefusalOnset)); n != 2 {
		t.Errorf("onset events = %d, want 2 (one per transition into refusal, inside one throttle window)", n)
	}
	if n := len(ofKind(d, events.KindHeartbeatRefusalClear)); n != 1 {
		t.Errorf("clear events = %d, want 1", n)
	}
}

func TestDaemonStatusCountsRefusalsByCause(t *testing.T) {
	d := refusalDaemon()
	dir := t.TempDir()
	a, _ := fileSeat(t, d, "agent-0", filepath.Join(dir, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"))
	b, _ := fileSeat(t, d, "agent-1", filepath.Join(dir, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"))
	c, _ := fileSeat(t, d, "agent-2", filepath.Join(dir, "gone", "cccccccccccccccccccccccccccccccc"))
	for _, key := range []string{a, b, c} {
		refusedBeat(t, d, key)
	}

	resp := d.handleDaemonStatus()
	if resp.Error != "" {
		t.Fatalf("daemon.status: %s", resp.Error)
	}
	var st DaemonStatus
	if err := json.Unmarshal(resp.Result, &st); err != nil {
		t.Fatalf("unmarshal daemon.status: %v", err)
	}
	if st.Refusals["token-file-missing"] != 2 || st.Refusals["token-dir-missing"] != 1 {
		t.Errorf("Refusals = %v, want token-file-missing 2 and token-dir-missing 1", st.Refusals)
	}
}

// A refusal is a symptom for S3 to read. Seeing it must not write the file,
// make the directory or mint a token, and it must still be on the record.
func TestARefusedBeatAloneTriggersNoRepair(t *testing.T) {
	d := refusalDaemon()
	dir := filepath.Join(t.TempDir(), "secrets")
	path := filepath.Join(dir, "0123456789abcdef0123456789abcdef")
	key, _ := fileSeat(t, d, "agent-0", path)
	before := storedSession(t, d, key)

	refusedBeat(t, d, key)

	got := storedSession(t, d, key)
	if got.RefusedCount != 1 {
		t.Errorf("RefusedCount = %d, want 1 (the refusal is recorded)", got.RefusedCount)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("the token directory exists after a refused beat (lstat error %v), want it untouched", err)
	}
	if got.HeartbeatTokenHash != before.HeartbeatTokenHash {
		t.Error("the token hash changed after a refused beat: a token was minted")
	}
}

func refusalStatusOf(t *testing.T, d *Daemon) DaemonStatus {
	t.Helper()
	resp := d.handleDaemonStatus()
	if resp.Error != "" {
		t.Fatalf("daemon.status: %s", resp.Error)
	}
	var st DaemonStatus
	if err := json.Unmarshal(resp.Result, &st); err != nil {
		t.Fatalf("unmarshal daemon.status: %v", err)
	}
	return st
}

// The gauge is the seats refused now; the total is the refusals themselves, by
// cause, since the daemon started.
func TestDaemonStatusKeepsTheGaugeAndTheCumulativeCount(t *testing.T) {
	d := refusalDaemon()
	path := filepath.Join(t.TempDir(), "0123456789abcdef0123456789abcdef")
	key, token := fileSeat(t, d, "agent-0", path)

	refusedBeat(t, d, key)
	refusedBeat(t, d, key)

	st := refusalStatusOf(t, d)
	if st.Refusals["token-file-missing"] != 1 {
		t.Errorf("Refusals = %v, want the one refused seat counted once", st.Refusals)
	}
	if st.RefusalsTotal["token-file-missing"] != 2 {
		t.Errorf("RefusalsTotal = %v, want the two refusals counted", st.RefusalsTotal)
	}

	// An accepted beat clears the seat from the gauge; the total keeps what happened.
	d.handleHeartbeat(mustMarshal(t, heartbeatParams{SessionKey: key, SessionToken: token, ContextPercent: 10}))
	st = refusalStatusOf(t, d)
	if len(st.Refusals) != 0 {
		t.Errorf("Refusals after the seat recovered = %v, want none", st.Refusals)
	}
	if st.RefusalsTotal["token-file-missing"] != 2 {
		t.Errorf("RefusalsTotal after recovery = %v, want it to keep the 2", st.RefusalsTotal)
	}
}

// A wrong token is an orphan, not a missing file: the notice keeps its
// stale-token cause and the sighting, on both paths, and the refusal record is
// left alone (design section 7, "A wrong-token refusal stays stale-token").
func TestAWrongTokenRefusalStaysStaleToken(t *testing.T) {
	d := refusalDaemon()
	path := filepath.Join(t.TempDir(), "0123456789abcdef0123456789abcdef")
	key, _ := fileSeat(t, d, "agent-0", path)
	_, peerToken := fileSeat(t, d, "agent-1", filepath.Join(t.TempDir(), "peer"))

	resp := d.handleHeartbeat(mustMarshal(t, heartbeatParams{SessionKey: key, SessionToken: peerToken, ContextPercent: 10}))
	if resp.Error == "" {
		t.Fatal("a heartbeat with a peer's token was accepted")
	}
	req := api.AccountLimitsRequest{Session: key, SessionToken: peerToken, Windows: []api.AccountWindow{{Name: "seven_day", UsedPercent: new(float64)}}}
	if resp := d.recordAccountLimits(req, time.Now().UTC()); resp.Error == "" {
		t.Fatal("an account.limits report with a peer's token was accepted")
	}

	got := storedSession(t, d, key)
	if got.RefusedCause != "" || got.RefusedCount != 0 || !got.RefusedSince.IsZero() {
		t.Errorf("a wrong-token refusal touched the record: cause %q count %d since %v", got.RefusedCause, got.RefusedCount, got.RefusedSince)
	}
	notices := ofKind(d, events.KindHeartbeatRefused)
	if len(notices) != 2 {
		t.Fatalf("heartbeat.refused events = %d, want 2 (one per path)", len(notices))
	}
	for _, ev := range notices {
		if strings.Contains(ev.Message, "token-file-") {
			t.Errorf("a wrong-token notice names a file cause: %q", ev.Message)
		}
	}
	if recs := d.orphanRecords(); len(recs) != 1 || recs[0].SessionKey != key {
		t.Errorf("orphan records = %+v, want the stale-token sighting for %s", recs, key)
	}
	if n := len(ofKind(d, events.KindHeartbeatRefusalOnset)); n != 0 {
		t.Errorf("onset events = %d, want none for a wrong token", n)
	}
}

// A record with no recorded token path is not a by-file seat: the generic
// no-token refusal stands, with no cause, no sighting and no record.
func TestANoTokenRefusalForARecordWithNoTokenPathStaysGeneric(t *testing.T) {
	d := refusalDaemon()
	key, _ := fileSeat(t, d, "agent-0", "")

	refusedBeat(t, d, key)

	got := storedSession(t, d, key)
	if got.RefusedCause != "" || got.RefusedCount != 0 {
		t.Errorf("cause %q count %d, want the record left alone", got.RefusedCause, got.RefusedCount)
	}
	notices := ofKind(d, events.KindHeartbeatRefused)
	if len(notices) != 1 || !strings.Contains(notices[0].Message, "presented no token") || strings.Contains(notices[0].Message, "token-") {
		t.Errorf("notices = %+v, want the one generic no-token message", notices)
	}
	if recs := d.orphanRecords(); len(recs) != 0 {
		t.Errorf("orphan records = %+v, want none: a no-token refusal with no path is a producer fault", recs)
	}
	if n := len(ofKind(d, events.KindHeartbeatRefusalOnset)); n != 0 {
		t.Errorf("onset events = %d, want none", n)
	}
}

// With no fingerprint on record there is nothing to compare, so a file that is
// there reads as present and is not called replaced.
func TestAFileWithNoRecordedFingerprintReadsAsPresent(t *testing.T) {
	d := refusalDaemon()
	path := filepath.Join(t.TempDir(), "0123456789abcdef0123456789abcdef")
	writeTestFile(t, path)
	key, _ := fileSeat(t, d, "agent-0", path)

	refusedBeat(t, d, key)

	notices := ofKind(d, events.KindHeartbeatRefused)
	if len(notices) != 1 || !strings.Contains(notices[0].Message, "token-file-present") {
		t.Errorf("notices = %+v, want one that names token-file-present", notices)
	}
	if recs := d.orphanRecords(); len(recs) != 1 {
		t.Errorf("orphan records = %+v, want the sighting a present file makes", recs)
	}
}

// An orphan presenting no token beside a live seat whose file is intact must not
// flap the seat's record: N alternating refused and accepted beats on one key
// leave no onset and no clear, while the sightings and the total count all N.
func TestAnOrphanBesideALiveSeatDoesNotFlapOnsetAndClear(t *testing.T) {
	const n = 20
	d := refusalDaemon()
	path := filepath.Join(t.TempDir(), "0123456789abcdef0123456789abcdef")
	writeTestFile(t, path)
	key, token := fileSeat(t, d, "agent-0", path)

	for range n {
		refusedBeat(t, d, key)
		if resp := d.handleHeartbeat(mustMarshal(t, heartbeatParams{SessionKey: key, SessionToken: token, ContextPercent: 10})); resp.Error != "" {
			t.Fatalf("the live seat's beat was refused: %s", resp.Error)
		}
	}

	if onset, clear := len(ofKind(d, events.KindHeartbeatRefusalOnset)), len(ofKind(d, events.KindHeartbeatRefusalClear)); onset != 0 || clear != 0 {
		t.Errorf("onset events %d, clear events %d over %d alternating beats, want none of either", onset, clear, n)
	}
	recs := d.orphanRecords()
	if len(recs) != 1 || recs[0].Count != n {
		t.Errorf("orphan records = %+v, want one sighting counted %d times", recs, n)
	}
	if got := refusalStatusOf(t, d).RefusalsTotal["token-file-present"]; got != n {
		t.Errorf("RefusalsTotal[token-file-present] = %d, want %d", got, n)
	}
	if got := refusalStatusOf(t, d).Refusals; len(got) != 0 {
		t.Errorf("Refusals gauge = %v, want none: the seat itself is not refused", got)
	}
}

// An lstat error that is not "no such file" says nothing about the file. Here a
// path component is a file, so lstat fails with ENOTDIR: the refusal stays
// generic, with no cause, no sighting and no record, and it is not called
// present.
func TestAnLstatErrorOtherThanNotExistLeavesTheRefusalGeneric(t *testing.T) {
	d := refusalDaemon()
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	writeTestFile(t, blocker)
	key, _ := fileSeat(t, d, "agent-0", filepath.Join(blocker, "0123456789abcdef0123456789abcdef"))

	refusedBeat(t, d, key)

	got := storedSession(t, d, key)
	if got.RefusedCause != "" || got.RefusedCount != 0 {
		t.Errorf("cause %q count %d, want the record left alone for an unreadable path", got.RefusedCause, got.RefusedCount)
	}
	notices := ofKind(d, events.KindHeartbeatRefused)
	if len(notices) != 1 || strings.Contains(notices[0].Message, "token-file-") || !strings.Contains(notices[0].Message, "presented no token") {
		t.Errorf("notices = %+v, want the one generic no-token message", notices)
	}
	if recs := d.orphanRecords(); len(recs) != 0 {
		t.Errorf("orphan records = %+v, want none", recs)
	}
	if st := refusalStatusOf(t, d); len(st.RefusalsTotal) != 0 {
		t.Errorf("RefusalsTotal = %v, want none for an unclassified refusal", st.RefusalsTotal)
	}
}
