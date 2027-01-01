package daemon

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// teamDescription is describe team's result: the stored team, with its
// fields unchanged, plus a schedule block per scheduled role
// (scheduled-runs section 5). Schedules is omitted for a team with no
// scheduled role, so its output is what it was before.
type teamDescription struct {
	api.Team
	teamBlocks
}

// MarshalJSON and UnmarshalJSON join the team's own encoding to the blocks.
// Without them api.Team's methods are promoted and the blocks are lost.
func (d teamDescription) MarshalJSON() ([]byte, error) {
	team, err := json.Marshal(d.Team)
	if err != nil {
		return nil, err
	}
	blocks, err := json.Marshal(d.teamBlocks)
	if err != nil || string(blocks) == "{}" {
		return team, err
	}
	return append(append(team[:len(team)-1:len(team)-1], ','), blocks[1:]...), nil
}

func (d *teamDescription) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &d.teamBlocks); err != nil {
		return err
	}
	return json.Unmarshal(b, &d.Team)
}

// teamBlocks is what describe adds beside the team. UnmarshalJSON reads the
// team from the same object, so these names are never team keys.
type teamBlocks struct {
	Schedules []scheduleDescription `json:"Schedules,omitempty"`
	// Conditions are standing conditions of the team's roles, such as a spawn
	// refused for its directory. Omitted when there are none.
	Conditions []roleCondition `json:"Conditions,omitempty"`
	// PendingShiftRequests are the roles' pending handoff requests with their
	// age and delivery count, so a request that never reached its seat or its
	// supervisor is seen here (docs/design/host-health-guard.md section 4.4).
	// Omitted when no role has one.
	PendingShiftRequests []shiftRequestDescription `json:"PendingShiftRequests,omitempty"`
	// StandingReplacements are the per-seat replacements in flight, each with
	// its predecessor, successor, cause and reason. Omitted when none stands.
	StandingReplacements []replacementDescription `json:"StandingReplacements,omitempty"`
	// PendingHibernateRequests are the open handoff requests of a hibernate,
	// one per seat, in the same shape and beside the shift requests above.
	PendingHibernateRequests []shiftRequestDescription `json:"PendingHibernateRequests,omitempty"`
}

// replacementDescription is one standing per-seat replacement as describe shows
// it (docs/design/per-seat-replace.md D9 part B).
type replacementDescription struct {
	Role        string    `json:"role"`
	Predecessor string    `json:"predecessor"`
	Successor   string    `json:"successor"`
	Cause       string    `json:"cause"`
	Reason      string    `json:"reason"`
	StartedAt   time.Time `json:"started_at"`
	Age         string    `json:"age"`
}

// shiftRequestDescription is one pending handoff request as describe shows it.
// DeliveredCount is the escalation envelopes marvel has published to the
// team's supervisor for it; 0 on an escalated request is the stuck state.
type shiftRequestDescription struct {
	Role              string    `json:"role"`
	Session           string    `json:"session"`
	Cause             string    `json:"cause"`
	RequestedAt       time.Time `json:"requested_at"`
	Age               string    `json:"age"`
	Escalated         bool      `json:"escalated"`
	EscalatedAt       time.Time `json:"escalated_at,omitzero"`
	DeliveredCount    int       `json:"delivered_count"`
	LastDeliveredAt   time.Time `json:"last_delivered_at,omitzero"`
	NoticeUndelivered string    `json:"notice_undelivered,omitempty"`
}

// roleCondition is one standing condition on a role, in the shape of a
// kubernetes condition: a type, a status, a message, and since when.
type roleCondition struct {
	Role    string    `json:"role"`
	Type    string    `json:"type"`
	Status  string    `json:"status"`
	Message string    `json:"message"`
	Since   time.Time `json:"since,omitzero"`
}

// scheduleDescription is one scheduled role's block. NextDue is null until
// the clock first sees the schedule (one reconcile tick after apply).
type scheduleDescription struct {
	Role       string     `json:"role"`
	Cron       string     `json:"cron"`
	Timezone   string     `json:"timezone"`
	StaleAfter string     `json:"stale_after"`
	NextDue    *time.Time `json:"next_due"`
	// Firing is the current firing's id, which names its due time.
	Firing    string `json:"firing,omitempty"`
	Frozen    bool   `json:"frozen,omitempty"`
	Suspended bool   `json:"suspended,omitempty"`
	// DSTWarning is set while the zone observes daylight saving and the
	// schedule has no dst_ack (design 2a, a tzdata change after apply).
	DSTWarning      string           `json:"dst_warning,omitempty"`
	Since           time.Time        `json:"since,omitzero"`
	LastSucceededAt time.Time        `json:"last_succeeded_at,omitzero"`
	Stale           bool             `json:"stale"`
	Runs            []runDescription `json:"runs"`
}

// runDescription is a run record as describe shows it: the record,
// result text included, plus its duration.
type runDescription struct {
	api.RunRecord
	Duration string `json:"duration"`
}

// libraryHoldConditions lists the team's held roles that shown does not
// already report: a role that wants no seat has no standing refusal.
func (d *Daemon) libraryHoldConditions(t api.Team, shown []roleCondition) []roleCondition {
	var out []roleCondition
	for _, h := range d.store.LibraryHolds() {
		role, ok := strings.CutPrefix(h.Key, t.Workspace+"/"+t.Name+"/")
		if !ok || slices.ContainsFunc(shown, func(c roleCondition) bool {
			return c.Role == role && strings.Contains(c.Message, h.Reason)
		}) {
			continue
		}
		out = append(out, roleCondition{Role: role, Type: "LibraryHeld", Status: "True", Message: h.Reason})
	}
	slices.SortFunc(out, func(a, b roleCondition) int { return strings.Compare(a.Role, b.Role) })
	return out
}

func (d *Daemon) describeTeam(key string) (teamDescription, error) {
	t, err := d.store.GetTeam(key)
	if err != nil {
		return teamDescription{}, err
	}
	out := teamDescription{Team: t}
	for _, r := range d.sessMgr.PlacementRefusals() {
		if r.Workspace == t.Workspace && r.Team == t.Name {
			out.Conditions = append(out.Conditions, roleCondition{
				Role: r.Role, Type: "PlacementRefused", Status: "True", Message: r.Message, Since: r.Since,
			})
		}
	}
	out.Conditions = append(out.Conditions, d.libraryHoldConditions(t, out.Conditions)...)
	out.Conditions = append(out.Conditions, d.exposureConditions(t)...)
	out.Conditions = append(out.Conditions, scheduleRefusedConditions(t)...)
	out.Conditions = append(out.Conditions, d.spawnLogConditions(t)...)
	out.Conditions = append(out.Conditions, d.postureConditions(t)...)
	now := time.Now()
	for _, key := range slices.Sorted(maps.Keys(t.ShiftRequests)) {
		req := t.ShiftRequests[key]
		out.PendingShiftRequests = append(out.PendingShiftRequests, shiftRequestDescription{
			Role: req.Role, Session: req.Session, Cause: req.Cause, RequestedAt: req.RequestedAt,
			Age: now.Sub(req.RequestedAt).Truncate(time.Second).String(), Escalated: req.Escalated, EscalatedAt: req.EscalatedAt,
			DeliveredCount: req.DeliveredCount, LastDeliveredAt: req.LastDeliveredAt,
			NoticeUndelivered: req.NoticeUndelivered,
		})
	}
	for _, key := range slices.Sorted(maps.Keys(t.Replacements)) {
		r := t.Replacements[key]
		out.StandingReplacements = append(out.StandingReplacements, replacementDescription{
			Role: r.Role, Predecessor: r.Predecessor, Successor: r.Successor, Cause: r.Cause, Reason: r.Reason,
			StartedAt: r.StartedAt, Age: now.Sub(r.StartedAt).Truncate(time.Second).String(),
		})
	}
	for _, session := range slices.Sorted(maps.Keys(t.HibernateRequests)) {
		req := t.HibernateRequests[session]
		role := ""
		if sess, err := d.store.GetSession(session); err == nil {
			role = sess.Role
		}
		out.PendingHibernateRequests = append(out.PendingHibernateRequests, shiftRequestDescription{
			Role: role, Session: req.Session, Cause: req.Cause, RequestedAt: req.RequestedAt,
			Age: now.Sub(req.RequestedAt).Truncate(time.Second).String(), Escalated: req.Escalated, EscalatedAt: req.EscalatedAt,
			DeliveredCount: req.DeliveredCount, LastDeliveredAt: req.LastDeliveredAt,
			NoticeUndelivered: req.NoticeUndelivered,
		})
	}
	for _, role := range t.Roles {
		if role.Schedule == nil {
			continue
		}
		s, _, _ := d.joinScheduleStatus(t, role)
		out.Schedules = append(out.Schedules, s)
	}
	return out, nil
}

// joinScheduleStatus is the declared-role-to-status join: a scheduled role's
// block joined to its stored status. describe team and get schedules both call
// it, so the two reads cannot drift. The stored status, and whether one
// exists, come back beside the block for the reader that needs more of it than
// the block carries.
func (d *Daemon) joinScheduleStatus(t api.Team, role api.Role) (scheduleDescription, api.ScheduleStatus, bool) {
	s := scheduleDescription{
		Role:       role.Name,
		Cron:       role.Schedule.Cron,
		Timezone:   role.Schedule.Timezone,
		StaleAfter: role.Schedule.StaleAfter.String(),
		Runs:       []runDescription{},
	}
	if _, observes := api.ScheduleZoneFacts(role.Schedule.Timezone, time.Now().UTC(), time.Now().UTC()); observes && !role.Schedule.DSTAck {
		s.DSTWarning = "timezone " + role.Schedule.Timezone + " observes daylight saving and the schedule has no dst_ack"
	}
	st, ok := d.store.GetScheduleStatus(t.Key() + "/" + role.Name)
	if !ok {
		return s, st, false
	}
	s.Since = st.Since
	s.LastSucceededAt = st.LastSucceededAt
	s.Stale = st.Stale
	s.Firing = st.Firing
	s.Frozen = st.Frozen
	s.Suspended = st.Suspended
	if !st.NextDueAt.IsZero() {
		next := st.NextDueAt
		s.NextDue = &next
	}
	// Newest first: the run an operator asks about is the last one.
	for i := len(st.History) - 1; i >= 0; i-- {
		r := st.History[i]
		// The stderr tail is the run record's, read by the operator's
		// reap; describe team does not show it (api.RunRecord).
		r.StderrTail = ""
		s.Runs = append(s.Runs, runDescription{
			RunRecord: r,
			Duration:  r.Duration().String(),
		})
	}
	return s, st, true
}

// postureConditions say why a team is not running all it declares after a
// reboot: held, or roles withheld at boot, and the resume-on-boot setting. A
// converging team with nothing withheld and the setting on gets none.
func (d *Daemon) postureConditions(t api.Team) []roleCondition {
	lift := d.liftCommand(t)
	var out []roleCondition
	held := t.Posture() == api.PostureHold
	if held {
		since := "since: not recorded"
		if !t.PostureSetAt.IsZero() {
			since = "since " + t.PostureSetAt.UTC().Format(time.RFC3339)
		}
		out = append(out, roleCondition{
			Type: "Held", Status: "True", Since: t.PostureSetAt,
			Message: "with no live seat, nothing starts; " + postureSetter(t.PostureSource) + ", " + since + "; " + lift + " lifts it",
		})
	}
	for _, role := range t.BootWithheld {
		out = append(out, roleCondition{
			Role: role, Type: "WithheldAtBoot", Status: "True",
			Message: "a resume on boot left this role out; " + lift + " releases it",
		})
	}
	resume := resumeOnBootCondition(t, d.bootCluster)
	if held || len(t.BootWithheld) > 0 || resume.Status == "False" {
		out = append(out, resume)
	}
	return out
}

// liftCommand is what an operator runs to end a team's hold or release its
// withheld roles. Converge refuses a hibernated team, which takes wake. A
// daemon that started suspended refuses both until resume, and this asks the
// same state the refusal does.
func (d *Daemon) liftCommand(t api.Team) string {
	verb, method := "converge", daemonrpc.MethodConverge
	if t.Hibernate != nil && t.Hibernate.State == api.HibernateHibernated {
		verb, method = "wake", daemonrpc.MethodTeamWake
	}
	lift := "`marvel " + verb + " " + t.Key() + "`"
	if d.suspendHeld.Load() && !startingAllows(daemonrpc.Request{Method: method}) {
		lift = "`marvel resume`, then " + lift
	}
	return lift
}

// postureSetter names the writer of a posture. A value it does not know is not
// guessed at.
func postureSetter(s api.PostureSource) string {
	switch s {
	case api.PostureSourceOperator:
		return "set by an operator command"
	case api.PostureSourceStart:
		return "set by the daemon at start"
	case api.PostureSourceBoot:
		return "set by resume on boot"
	}
	return "set by: not recorded"
}

// resumeOnBootCondition is the team's own setting as it reads now, the level it
// comes from, and which roles differ from it. Status is True only when every
// role resumes. It says nothing about what the last boot decided.
func resumeOnBootCondition(t api.Team, cluster *config.Cluster) roleCondition {
	clusterOn := cluster.ResumeOnBootEnabled()
	teamOn, from := true, "the default"
	switch {
	case !clusterOn:
		teamOn, from = false, "the cluster"
	case t.ResumeOnBoot != nil:
		teamOn, from = *t.ResumeOnBoot, "the team"
	case cluster != nil && cluster.ResumeOnBoot != nil:
		from = "the cluster"
	}
	var resume, stay []string
	for i := range t.Roles {
		if t.RoleResumesOnBoot(&t.Roles[i], clusterOn) {
			resume = append(resume, t.Roles[i].Name)
		} else {
			stay = append(stay, t.Roles[i].Name)
		}
	}
	status := "True"
	if len(stay) > 0 || len(t.Roles) == 0 {
		status = "False"
	}
	msg := onOff(teamOn) + ", from " + from
	if (teamOn && len(stay) > 0) || (!teamOn && len(resume) > 0) {
		if len(resume) > 0 {
			msg += "; on for: " + strings.Join(resume, ", ")
		}
		if len(stay) > 0 {
			msg += "; off for: " + strings.Join(stay, ", ")
		}
	}
	if len(t.Roles) == 0 {
		msg += "; no roles, so nothing resumes"
	}
	msg += "; this is the setting only: a team held by an operator, hibernated or not recently running stays held" +
		"; the cluster value is the one read at daemon start"
	return roleCondition{Type: "ResumeOnBoot", Status: status, Message: msg}
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// scheduleRefusedConditions names each stored scheduled role that is held
// because apply would refuse it now (aae-orc-iyun3 part c).
func scheduleRefusedConditions(t api.Team) []roleCondition {
	var out []roleCondition
	for i := range t.Roles {
		if keys := t.Roles[i].UnknownKeys; len(keys) > 0 {
			out = append(out, roleCondition{
				Role: t.Roles[i].Name, Type: "UnknownKeys", Status: "True",
				Message: "stored with keys this release does not know (" + strings.Join(keys, ", ") +
					"); it does not launch until an entry with no unknown key is applied",
			})
			continue
		}
		if why := t.Roles[i].Held; why != "" {
			out = append(out, roleCondition{
				Role: t.Roles[i].Name, Type: "ScheduleRefused", Status: "True",
				Message: why + "; it does not launch until a valid manifest is applied",
			})
		}
	}
	return out
}

// spawnLogConditions says, for each definition role, that no spawn line is
// written on this host. The role still starts.
func (d *Daemon) spawnLogConditions(t api.Team) []roleCondition {
	if d.sessMgr.Libraries == nil {
		return nil
	}
	if path, err := d.sessMgr.Libraries.SpawnLog(); err != nil || path != "" {
		return nil
	}
	var out []roleCondition
	for i := range t.Roles {
		if t.Roles[i].Definition != "" {
			out = append(out, roleCondition{
				Role: t.Roles[i].Name, Type: "Definition", Status: "True",
				Message: "no spawn log is set (companies.spawn_log); a launch is recorded on the session only",
			})
		}
	}
	return out
}
