package mail

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The local tier's stream and the prefixes of the durable names a seat's mail
// shim creates (docs/design/marvel-watcher.md section 11.3, A2). The agent id
// is split from the instance at the last underscore, as director does.
const (
	localStream    = "AGENT_INBOX"
	localPrefix    = "mcp_"
	globalPrefix   = "mcp_global_"
	seatMailTag    = "seatmail"
	readersClock   = "age on the reader's clock"
	noGlobalNote   = "no global address"
	noLiveNote     = "no live durable"
	noDurableNote  = "no durable"
	perDurableNote = "per durable"
)

// instanceShape is a seat consumer's name after "<prefix><agent id>_": director's
// 26-character instance and an optional suffix it knows (cmd/director-mcp,
// localinherit.go, seatDurableInstance and seatSuffix).
var instanceShape = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}(-role|-inherit|-[ao][0-9]+)?$`)

// inboxNames names a seat's local subjects in the order localFilters gives
// them, for the note that says which one has no reader.
var inboxNames = []string{"own", "role"}

// subjectToken is the address schema's character class for one subject
// segment. A name outside it could carry a wildcard or a separator into a
// filter, so it is refused.
var subjectToken = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// GlobalAddr is a seat's address on the global tier: the stream that holds it
// and the one subject it reads there.
type GlobalAddr struct {
	Stream  string
	Subject string
}

// SupervisorGlobal is a cluster supervisor's global address.
func SupervisorGlobal(cluster string) *GlobalAddr {
	return &GlobalAddr{Stream: "GLOBAL_TO_" + cluster, Subject: "global." + cluster + ".supervisor.inbox"}
}

// DirectorGlobal is the director's global address.
func DirectorGlobal() *GlobalAddr {
	return &GlobalAddr{Stream: "GLOBAL_TO_DIRECTOR", Subject: "global.director.inbox"}
}

// SeatMail computes a seat's MailState from a Queue, to the definitions of
// section 11.2: unread is mail not acked, read per durable from that durable's
// own floor, and age is on the broker's clock.
type SeatMail struct {
	Queue Queue
	// Global returns the seat's global address, or nil for a seat that has
	// none. A nil Global means no seat has one. It is the daemon's wiring that
	// knows which seats hold a global role.
	Global func(api.Session) *GlobalAddr
	// Now is the reader's own clock, used for ObservedAt and, when the broker
	// does not stamp its answers, for the age. Nil reads time.Now.
	Now func() time.Time
}

func (s *SeatMail) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// tier is one tier's reading of a seat: the rows read, the clock the ages run
// on, the latest ack, and the tier's note.
type tier struct {
	rows    []DurableRow
	at      time.Time
	lastAck time.Time
	note    string
}

// Read implements MailReader. It is the state of ReadRows.
func (s *SeatMail) Read(ctx context.Context, seat api.Session) (MailState, error) {
	_, st, err := s.ReadRows(ctx, seat)
	return st, err
}

// ReadRows reads the seat and returns the rows it read, one per durable (tier,
// name, live or inherited, pending, ack pending, ack floor, oldest sequence and
// its stored time), with the MailState computed from those rows. A tier that
// cannot be read makes the whole seat unknown and returns its error; a seat
// with no global address reads that tier unsupported and is read on the local
// tier alone.
func (s *SeatMail) ReadRows(ctx context.Context, seat api.Session) ([]DurableRow, MailState, error) {
	observed := s.now()
	if err := ctx.Err(); err != nil {
		return nil, UnknownState(seatMailTag, observed, err), err
	}
	filters, err := localFilters(seat)
	if err != nil {
		return nil, UnknownState(seatMailTag, observed, err), err
	}

	var notes []string
	local, err := s.readTier(ctx, TierLocal, localStream, localPrefix, seat.Name, filters)
	if err != nil {
		err = fmt.Errorf("local tier: %w", err)
		return nil, UnknownState(seatMailTag, observed, err), err
	}
	tiers := []tier{local}
	if local.note != "" {
		notes = append(notes, "local: "+local.note)
	}

	var g *GlobalAddr
	if s.Global != nil {
		g = s.Global(seat)
	}
	if g == nil {
		notes = append(notes, "global: "+noGlobalNote)
	} else {
		gt, err := s.readTier(ctx, TierGlobal, g.Stream, globalPrefix, seat.Name, []string{g.Subject})
		if err != nil {
			err = fmt.Errorf("global tier: %w", err)
			return nil, UnknownState(seatMailTag, observed, err), err
		}
		tiers = append(tiers, gt)
		if gt.note != "" {
			notes = append(notes, "global: "+gt.note)
		}
	}

	var rows []DurableRow
	for _, t := range tiers {
		rows = append(rows, t.rows...)
	}
	if len(rows) > 1 {
		notes = append(notes, perDurableNote)
	}
	return rows, aggregate(tiers, rows, observed, strings.Join(notes, "; ")), nil
}

// localFilters is the filter set a seat's local durable reads: its own inbox,
// and its role's inbox when it holds a role.
func localFilters(seat api.Session) ([]string, error) {
	toks := []struct{ name, v string }{{"workspace", seat.Workspace}, {"team", seat.Team}, {"agent id", seat.Name}}
	if seat.Role != "" {
		toks = append(toks, struct{ name, v string }{"role", seat.Role})
	}
	for _, t := range toks {
		if !subjectToken.MatchString(t.v) {
			return nil, fmt.Errorf("%s %q is not an addressable name", t.name, t.v)
		}
	}
	out := []string{"agent." + seat.Workspace + "." + seat.Team + "." + seat.Name + ".inbox"}
	if seat.Role != "" {
		out = append(out, "agent."+seat.Workspace+"."+seat.Team+".role."+seat.Role+".inbox")
	}
	return out, nil
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// readTier reads one tier of one seat.
func (s *SeatMail) readTier(ctx context.Context, which Tier, stream, prefix, id string, filters []string) (tier, error) {
	ds, err := s.Queue.Durables(ctx, stream)
	if err != nil {
		return tier{}, err
	}
	at, note := ds.At, ""
	if at.IsZero() {
		at, note = s.now(), readersClock
	}

	// A seat's reader is one consumer over all its subjects, or one consumer
	// for each (director's shape: testdata/director_durables.json). A consumer
	// on any other subject, such as one inherited with another seat's inbox, is
	// not this seat's reader.
	var mine []Durable
	for _, d := range ds.List {
		rest, ok := strings.CutPrefix(d.Name, prefix+id+"_")
		// Another underscore means a longer id that starts with this one.
		if !ok || strings.Contains(rest, "_") {
			continue
		}
		shape := instanceShape.FindStringSubmatch(rest)
		if shape == nil {
			return tier{}, fmt.Errorf("consumer %q claims seat %q and is not a seat consumer's name", d.Name, id)
		}
		// The plain name reads the own inbox or all of them, and "-role" the
		// role inbox. A consumer director makes to take over old mail owes a
		// fixed set of messages, so its count is not the seat's unread.
		switch shape[1] {
		case "":
			if sameSet(d.Filters, filters) || sameSet(d.Filters, filters[:1]) {
				mine = append(mine, d)
			}
		case "-role":
			if len(filters) > 1 && sameSet(d.Filters, filters[1:]) {
				mine = append(mine, d)
			}
		}
	}

	var chosen []Durable
	var departed, missing []int
	taken := map[string]bool{}
	heldBy := map[int]string{} // subject index to the departed durable chosen
	for i, subject := range filters {
		var live, gone []Durable
		for _, d := range mine {
			switch {
			case !slices.Contains(d.Filters, subject):
			case d.Live:
				live = append(live, d)
			default:
				gone = append(gone, d)
			}
		}
		switch {
		case len(live) > 0:
		case len(gone) > 0:
			// A successor resumes where its predecessor left off, so the
			// departed durable that acked furthest holds the floor and supplies
			// the counts.
			best := gone[0]
			for _, d := range gone[1:] {
				if d.AckFloor > best.AckFloor || (d.AckFloor == best.AckFloor && d.LastAck.After(best.LastAck)) {
					best = d
				}
			}
			live = []Durable{best}
			departed = append(departed, i)
			heldBy[i] = best.Name
		default:
			missing = append(missing, i)
		}
		for _, d := range live {
			if !taken[d.Name] {
				taken[d.Name] = true
				chosen = append(chosen, d)
			}
		}
	}

	if len(chosen) == 0 {
		// No durable at all: a successor would read everything the inbox holds
		// on the seat's subjects, from floor 0.
		row, err := s.readUnheld(ctx, which, stream, filters)
		if err != nil {
			return tier{}, err
		}
		return tier{rows: []DurableRow{row}, at: at, note: join(note, noDurableNote)}, nil
	}

	// A departed durable of both inboxes stands only for the inbox it was
	// chosen for: what the other inbox's reader acked since is not unread.
	for i, d := range chosen {
		if d.Live || len(d.Filters) < 2 {
			continue
		}
		var covers []int
		for _, j := range departed {
			if heldBy[j] == d.Name {
				covers = append(covers, j)
			}
		}
		if len(covers) == len(filters) {
			continue
		}
		subject := filters[covers[0]]
		n, err := s.Queue.Count(ctx, stream, []string{subject})
		if err != nil {
			return tier{}, err
		}
		// The durable's counts are over both inboxes and the stream's over all
		// it holds on one, so the smaller bounds the depth, and with nothing on
		// this one above its floor there is nothing unread.
		n = min(n, d.Pending+d.AckPending)
		above := d.AckFloor
		if d.Start > 0 {
			above = max(above, d.Start-1)
		}
		_, found, err := s.Queue.Oldest(ctx, stream, above, []string{subject})
		if err != nil {
			return tier{}, err
		}
		if !found {
			n = 0
		}
		chosen[i].Filters = []string{subject}
		chosen[i].AckPending = min(n, d.AckPending)
		chosen[i].Pending = n - chosen[i].AckPending
	}

	if len(departed) == len(filters) {
		note = join(note, noLiveNote)
	} else {
		for _, i := range departed {
			note = join(note, noLiveNote+" on the "+inboxNames[i]+" inbox")
		}
	}
	for _, i := range missing {
		note = join(note, noDurableNote+" on the "+inboxNames[i]+" inbox")
	}
	t, err := s.readDurables(ctx, which, stream, filters, at, note, chosen)
	if err != nil {
		return tier{}, err
	}
	for _, i := range missing {
		row, err := s.readUnheld(ctx, which, stream, filters[i:i+1])
		if err != nil {
			return tier{}, err
		}
		row.subject = filters[i]
		t.rows = append(t.rows, row)
	}
	return t, nil
}

// readUnheld is the row for subjects no durable reads: everything the stream
// holds on them.
func (s *SeatMail) readUnheld(ctx context.Context, which Tier, stream string, subjects []string) (DurableRow, error) {
	n, err := s.Queue.Count(ctx, stream, subjects)
	if err != nil {
		return DurableRow{}, err
	}
	row := DurableRow{Tier: which, Pending: n}
	first, found, err := s.Queue.Oldest(ctx, stream, 0, subjects)
	if err != nil {
		return DurableRow{}, err
	}
	if found {
		row.OldestSeq, row.OldestStored = first.Seq, first.Stored
	}
	return row, nil
}

// readDurables reads each durable from its own floor and returns a row for
// each. aggregate takes the tier's depth and age from the rows: two live
// sessions of one seat each hold their own copy of the mail, so their counts
// are never summed and their floors never merged.
func (s *SeatMail) readDurables(ctx context.Context, which Tier, stream string, filters []string, at time.Time, note string, ds []Durable) (tier, error) {
	t := tier{at: at, note: note}
	for _, d := range ds {
		row := DurableRow{Tier: which, Name: d.Name, Live: d.Live, Pending: d.Pending, AckPending: d.AckPending, AckFloor: d.AckFloor}
		if len(d.Filters) < len(filters) {
			row.subject = d.Filters[0]
		}
		// With nothing pending the stream may still hold mail above the floor
		// that this durable never delivers, so it has no oldest message.
		if d.Pending+d.AckPending > 0 {
			above := d.AckFloor
			if d.Start > 0 {
				above = max(above, d.Start-1)
			}
			first, found, err := s.Queue.Oldest(ctx, stream, above, d.Filters)
			if err != nil {
				return tier{}, err
			}
			if found {
				row.OldestSeq, row.OldestStored = first.Seq, first.Stored
			}
		}
		t.rows = append(t.rows, row)
		if d.LastAck.After(t.lastAck) {
			t.lastAck = d.LastAck
		}
	}
	return t, nil
}

func ageAt(at, stored time.Time) time.Duration {
	if d := at.Sub(stored); d > 0 {
		return d
	}
	return 0
}

func join(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// aggregate computes the seat's state from the rows of the tiers that were
// read. Within a tier the oldest age is the maximum over its rows, and the depth
// and the ack-pending count are the maximum over the rows that read the same
// mail, summed across the seat's subjects when each has its own rows; across tiers the depth and the ack-pending count
// are summed and the oldest age is the maximum. The floor and the oldest
// sequence belong to one durable, so they carry a value only when exactly one
// row was read.
func aggregate(tiers []tier, rows []DurableRow, observed time.Time, note string) MailState {
	var depth, ackPending int64
	var age time.Duration
	var lastAck time.Time
	for _, t := range tiers {
		var d, a int64
		bySubject, ackBySubject := map[string]int64{}, map[string]int64{}
		for _, r := range t.rows {
			if r.subject == "" {
				d = max(d, r.Pending+r.AckPending)
				a = max(a, r.AckPending)
			} else {
				bySubject[r.subject] = max(bySubject[r.subject], r.Pending+r.AckPending)
				ackBySubject[r.subject] = max(ackBySubject[r.subject], r.AckPending)
			}
			if r.OldestSeq != 0 {
				age = max(age, ageAt(t.at, r.OldestStored))
			}
		}
		var sum, ackSum int64
		for subject, n := range bySubject {
			sum += n
			ackSum += ackBySubject[subject]
		}
		depth += max(d, sum)
		ackPending += max(a, ackSum)
		if t.lastAck.After(lastAck) {
			lastAck = t.lastAck
		}
	}
	oldest := DurationOf(age)
	if slices.ContainsFunc(rows, func(r DurableRow) bool { return r.Pending+r.AckPending > 0 && r.OldestSeq == 0 }) {
		// A row counts mail and no oldest message was read for it, as after a
		// purge between the two reads: the seat's age is not known, and another
		// row's oldest does not stand for it.
		oldest = Duration{}
	}
	st := MailState{
		Depth:      CountOf(depth),
		AckPending: CountOf(ackPending),
		OldestAge:  oldest,
		LastAckAt:  NeverTime(),
		ObservedAt: observed,
		Source:     seatMailTag,
		Note:       note,
	}
	if !lastAck.IsZero() {
		st.LastAckAt = TimeOf(lastAck)
	}
	if len(rows) == 1 {
		st.AckFloor = SeqOf(rows[0].AckFloor)
		st.OldestSeq = SeqOf(rows[0].OldestSeq)
	} else {
		st.AckFloor = UnsupportedSeq()
		st.OldestSeq = UnsupportedSeq()
	}
	return st
}
