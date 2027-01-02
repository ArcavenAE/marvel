package daemon

import (
	"sort"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/register"
)

// registerRows is the seat register: one row for each live session, built by
// register.Build and ordered by seat key. A session whose team or role no
// longer resolves still gets a row, with the duties every seat carries. The
// rows describe seats that exist, so the synthetic rows get sessions adds for a
// role that is down in its backoff window have no row here. A cell with
// nothing held stays unmeasured.
func (d *Daemon) registerRows() []register.Row {
	live := d.store.ListSessions()
	rows := make([]register.Row, 0, len(live))
	pass := d.newRegisterPass()
	for i := range live {
		rows = append(rows, d.registerRow(live[i], pass))
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Seat < rows[j].Seat })
	return rows
}

// registerRowFor is the register row of one session. get register and describe
// session both read it here, so the two cannot differ.
func (d *Daemon) registerRowFor(s api.Session) register.Row {
	return d.registerRow(s, d.newRegisterPass())
}

// registerRow builds one session's row from what the daemon holds and what this
// pass has read.
func (d *Daemon) registerRow(s api.Session, pass *registerPass) register.Row {
	return register.Build(register.Input{
		Seat:           s.Key(),
		Duties:         config.ResolvedDuties(d.roleOfSession(s)),
		ObservedDuties: d.observedDuties(s.Key()),
		Mail:           d.mailInput(s, d.watcherClock()),
		Login:          pass.login(s),
		Pane:           pass.pane(s),
		Held:           d.heldCells(s),
	})
}

// heldCells reads the register's values off the session record, and the host
// as the reply stamp reads it. Nothing here probes a seat.
// The pane listing and the login rows are read in register_observed.go.
func (d *Daemon) heldCells(s api.Session) register.Held {
	h := register.Held{
		Role: s.Role, Team: s.Team, Harness: s.Runtime.Name, Since: s.CreatedAt,
		Version: s.HarnessVersion, VersionAt: s.HarnessVersionAt,
		DaemonStart: d.startedAt,
	}
	// A stamp after the time of this read is no beat that has arrived. The wall
	// clock can be set back, so the beat's age is also read as time since boot:
	// with no such clock, now or at the beat, nothing is said.
	now, wall := d.uptime(), d.watcherClock()
	if !s.HeartbeatArrivedAt.After(wall) && now > 0 && s.ArrivalUptime != api.ArrivalUnreadable {
		h.Beat = s.HeartbeatArrivedAt
		// It says so only where the wall clock would still read the beat as
		// fresh. Elsewhere the beat has expired by its own time already.
		lapsed := s.ArrivalUptime == 0 || now-s.ArrivalUptime > register.BeatValidFor
		h.BeatLapsed = lapsed && !wall.After(h.Beat.Add(register.BeatValidFor))
	}
	if d.readHostName != nil {
		if name, err := d.readHostName(); err == nil {
			h.Host, h.HostAt = daemonrpc.ShortHost(name), d.watcherClock()
		}
	}
	return h
}

// uptime is the time since the host booted, or zero when it cannot be read.
func (d *Daemon) uptime() time.Duration {
	if d.uptimeNow != nil {
		return d.uptimeNow()
	}
	return api.Uptime()
}

// observedDuties is the seat's stored duty readings, the duty.<name> family
// only. The withdrawn family is not built (api.ErrWithdrawalNotBuilt) and stays
// out of the row. Each cell is the record's own value, times and source: the
// store closes the source vocabulary at write, so no free text can arrive here.
func (d *Daemon) observedDuties(seat string) map[string]register.Cell {
	all := d.store.SeatReadiness(seat)
	out := make(map[string]register.Cell, len(all))
	for name, c := range all {
		if strings.HasPrefix(name, "duty.") {
			out[name] = c
		}
	}
	return out
}

// roleOfSession is the role a session belongs to, or the zero role when its
// team or role is no longer in the store.
func (d *Daemon) roleOfSession(s api.Session) api.Role {
	t, err := d.store.GetTeam(s.Workspace + "/" + s.Team)
	if err != nil {
		return api.Role{}
	}
	for _, r := range t.Roles {
		if r.Name == s.Role {
			return r
		}
	}
	return api.Role{}
}

// describedSession is what describe session returns: the session as before,
// flattened, and its register row under one new key.
type describedSession struct {
	api.Session
	Register  register.Row    `json:"register"`
	Heartbeat *heartbeatBlock `json:"heartbeat,omitempty"`
}
