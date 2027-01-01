package mail_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/mail"
	"github.com/arcavenae/marvel/internal/mail/mailtest"
)

// directorNames reads the shared fixture and gives the seat's two consumer
// names and filter subjects, keyed "own" and "role".
func directorNames(t *testing.T) (names, filters map[string]string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/director_durables.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Name     string `json:"name"`
		Durables []struct {
			Inbox  string `json:"inbox"`
			Suffix string `json:"suffix"`
			Filter string `json:"filter"`
		} `json:"durables"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	fill := strings.NewReplacer("{workspace}", seat.Workspace, "{team}", seat.Team,
		"{id}", seat.Name, "{role}", seat.Role, "{instance}", "01000000000000000000000001")
	names, filters = map[string]string{}, map[string]string{}
	for _, d := range f.Durables {
		names[d.Inbox] = fill.Replace(f.Name) + d.Suffix
		filters[d.Inbox] = fill.Replace(d.Filter)
	}
	if filters["own"] != inbox || filters["role"] != roleInbox {
		t.Fatalf("fixture filters %v are not the seat's inboxes %q and %q", filters, inbox, roleInbox)
	}
	return names, filters
}

func wantNote(t *testing.T, note string, parts []string, never ...string) {
	t.Helper()
	got := strings.Split(note, "; ")
	has := func(p string) bool {
		for _, g := range got {
			if strings.TrimPrefix(g, "local: ") == p {
				return true
			}
		}
		return false
	}
	for _, p := range parts {
		if !has(p) {
			t.Errorf("Note = %q, want the part %q", note, p)
		}
	}
	for _, p := range never {
		if has(p) {
			t.Errorf("Note = %q, must not carry %q", note, p)
		}
	}
}

func wantMail(t *testing.T, f *fixture, depth int64, age time.Duration, parts []string, never ...string) {
	t.Helper()
	got := read(t, f.reader(nil))
	if v := need[int64](t, "Depth", got.Depth); v != depth {
		t.Errorf("Depth = %d, want %d", v, depth)
	}
	if v := need[time.Duration](t, "OldestAge", got.OldestAge); v != age {
		t.Errorf("OldestAge = %v, want %v", v, age)
	}
	wantNote(t, got.Note, parts, never...)
}

var noReaderNotes = []string{
	"no durable", "no live durable",
	"no durable on the own inbox", "no durable on the role inbox",
	"no live durable on the own inbox", "no live durable on the role inbox",
}

// The two consumers director makes are a reader for the seat. With nothing
// pending on either there is no age, whatever the subjects still hold.
func TestDirectorsTwoConsumersReadAsTheSeatsReader(t *testing.T) {
	f := newFixture(t)
	f.publish(inbox, 1, 2)
	f.publish(roleInbox, 3)
	n, s := directorNames(t)
	f.durable(n["own"], true, 2, s["own"])
	f.durable(n["role"], true, 3, s["role"])

	wantMail(t, f, 0, 0, nil, noReaderNotes...)
}

// A consumer that started past the old mail has acked none of it and has
// nothing pending: that mail is not its age.
func TestAConsumerWithNothingPendingHasNoAge(t *testing.T) {
	f := newFixture(t)
	f.publish(inbox, 1, 2)
	f.publish(roleInbox, 3)
	n, s := directorNames(t)
	f.q.AddDurable(stream, mailtest.DurableSpec{Name: n["own"], Live: true, Start: 10, Filters: []string{s["own"]}})
	f.q.AddDurable(stream, mailtest.DurableSpec{Name: n["role"], Live: true, Start: 10, Filters: []string{s["role"]}})

	wantMail(t, f, 0, 0, nil, noReaderNotes...)
}

// A consumer that started part way has its age from its own first pending
// message, never from one before its start.
func TestAConsumersAgeBeginsAtItsStart(t *testing.T) {
	f := newFixture(t)
	f.publish(inbox, 1, 2, 5)
	n, s := directorNames(t)
	f.q.AddDurable(stream, mailtest.DurableSpec{Name: n["own"], Live: true, Start: 4, Filters: []string{s["own"]}})
	f.durable(n["role"], true, 0, s["role"])

	wantMail(t, f, 1, 55*time.Minute, nil, noReaderNotes...)
}

// The two inboxes hold different mail: the depth is their sum and the age is
// the older one's.
func TestTheWorseOfTheTwoInboxesGivesTheAge(t *testing.T) {
	f := newFixture(t)
	f.publish(inbox, 1, 5, 6)
	f.publish(roleInbox, 2, 3)
	n, s := directorNames(t)
	f.durable(n["own"], true, 1, s["own"])
	f.durable(n["role"], true, 2, s["role"])

	wantMail(t, f, 3, 57*time.Minute, nil, noReaderNotes...)
}

// One reader of the two: the note names the inbox that has none, and that
// inbox's mail still counts.
func TestAMissingReaderIsNamed(t *testing.T) {
	for _, tc := range []struct{ have, missing string }{{"own", "role"}, {"role", "own"}} {
		t.Run("no "+tc.missing, func(t *testing.T) {
			f := newFixture(t)
			f.publish(inbox, 1)
			f.publish(roleInbox, 2)
			n, s := directorNames(t)
			f.durable(n[tc.have], true, 2, s[tc.have])

			age := 59 * time.Minute
			if tc.missing == "role" {
				age = 58 * time.Minute
			}
			wantMail(t, f, 1, age, []string{"no durable on the " + tc.missing + " inbox"}, "no durable")
		})
	}
}

// A reader that has departed is named beside a live one.
func TestADepartedReaderIsNamed(t *testing.T) {
	f := newFixture(t)
	n, s := directorNames(t)
	f.durable(n["own"], true, 0, s["own"])
	f.durable(n["role"], false, 0, s["role"])

	wantMail(t, f, 0, 0, []string{"no live durable on the role inbox"}, "no live durable", "no durable")
}

// A consumer that took over another seat's inbox is not this seat's reader.
func TestAConsumerOnAnotherInboxIsNotCounted(t *testing.T) {
	f := newFixture(t)
	other := "agent.aae.arcaven.builder-9.inbox"
	f.publish(other, 1, 2)
	n, s := directorNames(t)
	f.durable(n["own"], true, 0, s["own"])
	f.durable(n["role"], true, 0, s["role"])
	f.durable(n["own"]+"-inherit", true, 0, other)

	wantMail(t, f, 0, 0, nil, noReaderNotes...)
}

// The role inbox is shared: another seat's role consumer reads the same
// subject and is not this seat's reader.
func TestAnotherSeatsRoleConsumerIsNotThisSeatsReader(t *testing.T) {
	f := newFixture(t)
	f.publish(roleInbox, 1, 2)
	n, s := directorNames(t)
	f.durable(n["own"], true, 0, s["own"])
	f.durable("mcp_builder-1_01000000000000000000000001-role", true, 2, s["role"])

	wantMail(t, f, 2, 59*time.Minute, []string{"no durable on the role inbox"}, "no durable")
}

// A departed consumer on the own inbox is named, and still supplies the floor.
func TestADepartedOwnReaderIsNamed(t *testing.T) {
	f := newFixture(t)
	f.publish(inbox, 1, 2, 3)
	n, s := directorNames(t)
	f.durable(n["own"], false, 2, s["own"])
	f.durable(n["role"], true, 0, s["role"])

	wantMail(t, f, 1, 57*time.Minute, []string{"no live durable on the own inbox"}, "no live durable", "no durable")
}

// Mail delivered and not acked is unread on each consumer.
func TestDeliveredAndUnackedMailCountsOnBothConsumers(t *testing.T) {
	f := newFixture(t)
	f.publish(inbox, 2, 3)
	f.publish(roleInbox, 4, 5)
	n, s := directorNames(t)
	f.q.AddDurable(stream, mailtest.DurableSpec{Name: n["own"], Live: true, AckPending: 2, Filters: []string{s["own"]}})
	f.q.AddDurable(stream, mailtest.DurableSpec{Name: n["role"], Live: true, AckPending: 1, Filters: []string{s["role"]}})

	wantMail(t, f, 4, 58*time.Minute, nil, noReaderNotes...)
	if v := need[int64](t, "AckPending", read(t, f.reader(nil)).AckPending); v != 3 {
		t.Errorf("AckPending = %d, want 3", v)
	}
}

// Mail is pending and the read of its oldest finds nothing, as after a purge
// between the two reads: the age is not known, and is never a zero.
func TestPendingMailWithNoOldestHasNoKnownAge(t *testing.T) {
	f := newFixture(t)
	n, s := directorNames(t)
	f.q.AddDurable(stream, mailtest.DurableSpec{Name: n["own"], Live: true, AckPending: 2, Filters: []string{s["own"]}})
	f.durable(n["role"], true, 0, s["role"])

	got := read(t, f.reader(nil))

	if v := need[int64](t, "Depth", got.Depth); v != 2 {
		t.Errorf("Depth = %d, want 2", v)
	}
	if v, ok := got.OldestAge.Value(); ok {
		t.Errorf("OldestAge = %v with no oldest message read, want unknown", v)
	}
}

// A departed consumer of both inboxes stands only for the inbox that has no
// live one: what the live one acked is not unread again.
func TestADepartedCombinedReaderCountsOnlyTheInboxWithNoLiveReader(t *testing.T) {
	for _, tc := range []struct {
		name  string
		role  []uint64
		depth int64
		age   time.Duration
	}{
		{"nothing on the role inbox", nil, 0, 0},
		{"mail on the role inbox", []uint64{4, 5}, 2, 56 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.publish(inbox, 1, 2, 3)
			f.publish(roleInbox, tc.role...)
			n, s := directorNames(t)
			f.durable("mcp_builder-0_0100000000000000000000000D", false, 0, s["own"], s["role"])
			f.durable(n["own"], true, 3, s["own"])

			wantMail(t, f, tc.depth, tc.age, []string{"no live durable on the role inbox"}, "no durable")
		})
	}
}

// failOldestOn fails the read of the oldest message on one subject.
type failOldestOn struct {
	mail.Queue
	subject string
}

func (q failOldestOn) Oldest(ctx context.Context, stream string, above uint64, subjects []string) (mail.Msg, bool, error) {
	if len(subjects) == 1 && subjects[0] == q.subject {
		return mail.Msg{}, false, errors.New("oldest read failed")
	}
	return q.Queue.Oldest(ctx, stream, above, subjects)
}

// The departed consumer of both inboxes acked the role mail, and its count is
// of own mail the live consumer has since acked: nothing is unread. A read that
// fails is unknown, never nothing.
func TestANarrowedDepartedReaderWithNothingAboveItsFloorCountsNothing(t *testing.T) {
	f := newFixture(t)
	f.publish(roleInbox, 1, 2)
	f.publish(inbox, 6, 7, 8)
	n, s := directorNames(t)
	f.durable("mcp_builder-0_0100000000000000000000000D", false, 5, s["own"], s["role"])
	f.durable(n["own"], true, 8, s["own"])

	wantMail(t, f, 0, 0, []string{"no live durable on the role inbox"}, "no durable")

	r := f.reader(nil)
	r.Queue = failOldestOn{Queue: f.q, subject: roleInbox}
	got, err := r.Read(context.Background(), seat)
	if err == nil {
		t.Error("Read gave no error when the oldest message could not be read")
	}
	if v, ok := got.Depth.Value(); ok {
		t.Errorf("Depth = %d after a failed read, want unknown", v)
	}
}

// Every reader that counts mail needs an oldest message for the age to be
// known: one readable inbox does not speak for the other.
func TestOneReadableOldestDoesNotGiveTheAge(t *testing.T) {
	f := newFixture(t)
	f.publish(inbox, 59)
	n, s := directorNames(t)
	f.durable(n["own"], true, 0, s["own"])
	f.q.AddDurable(stream, mailtest.DurableSpec{Name: n["role"], Live: true, AckPending: 2, Filters: []string{s["role"]}})

	got := read(t, f.reader(nil))

	if v := need[int64](t, "Depth", got.Depth); v != 3 {
		t.Errorf("Depth = %d, want 3", v)
	}
	if v, ok := got.OldestAge.Value(); ok {
		t.Errorf("OldestAge = %v while one inbox's oldest was not read, want unknown", v)
	}
}

// A consumer director makes to take over old mail ("-a<n>", "-o<n>",
// "-inherit") owes a fixed set of messages and is not the seat's reader.
func TestATakeOverConsumerIsSkipped(t *testing.T) {
	for _, suffix := range []string{"-a1", "-o2", "-inherit"} {
		t.Run(suffix+" beside the role reader", func(t *testing.T) {
			f := newFixture(t)
			f.publish(roleInbox, 1, 2)
			n, s := directorNames(t)
			f.durable(n["own"], true, 0, s["own"])
			f.durable(n["role"], true, 2, s["role"])
			f.durable(n["own"]+suffix, true, 0, s["role"])

			wantMail(t, f, 0, 0, nil, noReaderNotes...)
		})
		t.Run(suffix+" alone", func(t *testing.T) {
			f := newFixture(t)
			f.publish(roleInbox, 1, 2)
			n, s := directorNames(t)
			f.durable(n["own"], true, 0, s["own"])
			f.durable(n["own"]+suffix, true, 2, s["role"])

			wantMail(t, f, 2, 59*time.Minute, []string{"no durable on the role inbox"}, "no durable")
		})
	}
}

// The plain name reads the own inbox or both, and "-role" the role inbox. A
// name with the other's filter is not that reader.
func TestANameAndFilterThatDisagreeAreNotAReader(t *testing.T) {
	f := newFixture(t)
	f.publish(roleInbox, 1)
	n, s := directorNames(t)
	f.durable(n["own"], true, 0, s["own"])
	f.durable(n["own"], true, 1, s["role"])

	wantMail(t, f, 1, 59*time.Minute, []string{"no durable on the role inbox"}, "no durable")
}

// A name that claims the seat and is not director's shape is not read past:
// the seat's mail is unknown.
func TestAMalformedNameThatClaimsTheSeatIsUnknown(t *testing.T) {
	n, s := directorNames(t)
	for _, name := range []string{"mcp_builder-0_unexpected", n["own"] + "-more", n["own"] + "X"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.publish(inbox, 1)
			f.durable(name, false, 1, s["own"])

			got, err := f.reader(nil).Read(context.Background(), seat)

			if err == nil {
				t.Error("Read gave no error for a name that claims the seat")
			}
			if v, ok := got.Depth.Value(); ok {
				t.Errorf("Depth = %d, want unknown", v)
			}
		})
	}
}
