package team

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"

	"github.com/arcavenae/marvel/contracts/go/envelope"
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// successor is the next session a shift would make for role.
func (c *Controller) successor(t *api.Team, role *api.Role) *api.Session {
	return &api.Session{
		Name:       fmt.Sprintf("%s-%s-g%d-%d", t.Name, role.Name, t.Generation, c.nextIndex(t, role, t.Generation)),
		Workspace:  t.Workspace,
		Team:       t.Name,
		Role:       role.Name,
		Generation: t.Generation,
		Runtime:    role.Runtime,
		Definition: role.Definition,
		WorkDir:    c.placement(t, role),
		Task:       role.Task,
	}
}

// shiftCheck takes a verdict for every role of the shift. No role that names a
// definition is touched before every such role has its verdict; a role without
// one is repaired as usual, at the old generation. A refused role is left out;
// with every role refused the shift ends where it began. Caller holds c.mu.
func (c *Controller) shiftCheck(t *api.Team) {
	// A role being checked is not reconciled: a role with all its seats has
	// its finished check dropped, and the check would start over each pass.
	for i := range t.Roles {
		if !slices.Contains(t.Shift.Roles, t.Roles[i].Name) || t.Roles[i].Definition == "" {
			c.reconcileRoleAt(t, &t.Roles[i], shiftRepairGeneration(t, t.Roles[i].Name))
		}
	}
	checked := map[string]bool{}
	for name, ok := range t.Shift.Checked {
		checked[name] = ok
	}
	waiting := false
	var passed []string
	for _, name := range t.Shift.Roles {
		if _, done := checked[name]; !done {
			role := roleOf(t, name)
			if role == nil || role.Definition == "" || role.Schedule != nil || cannotStartAgain(role) {
				checked[name] = true
			} else if refused, pending := c.sessMgr.CheckStart(c.successor(t, role)); pending {
				waiting = true
				continue
			} else {
				checked[name] = !refused
			}
		}
		if checked[name] {
			passed = append(passed, name)
		}
	}
	c.reportCheckRefusals(t)
	// Verdicts are only ever added, so an equal count means nothing changed.
	if waiting && len(checked) == len(t.Shift.Checked) {
		return
	}
	next := t.Shift
	next.Checked = checked
	if waiting {
		c.storeShift(t, t.Generation, next)
		return
	}
	// Said once, as the shift leaves the checking step, for each role left out.
	for _, name := range t.Shift.Roles {
		if !checked[name] {
			c.sayLeftOut(t, name)
		}
	}
	if len(passed) == 0 {
		c.endWithNoRole(t)
		return
	}
	next.Phase, next.Roles, next.Checked, next.StartedAt = api.ShiftLaunching, passed, nil, c.nowUTC()
	c.storeShift(t, t.Generation, next)
}

// sayLeftOut raises the event for a role this shift leaves out. The refusal's
// own event is raised once for a hold, so a later shift would say nothing.
func (c *Controller) sayLeftOut(t *api.Team, role string) {
	why, _ := c.sessMgr.StandingRefusal(t.Workspace + "/" + t.Name + "/" + role)
	events.Emit(c.Events, events.Event{
		Kind:      events.KindSessionPlacementRefused,
		Severity:  events.SeverityWarning,
		Workspace: t.Workspace,
		Team:      t.Name,
		Role:      role,
		Message:   fmt.Sprintf("shift leaves out role %s: %s", role, why),
	})
}

// endWithNoRole ends a shift that has no role left to shift, at the generation
// it began from. With a seat kept at the new generation it ends there instead,
// so that the next shift replaces that seat.
func (c *Controller) endWithNoRole(t *api.Team) {
	generation := t.Shift.OldGeneration
	for _, sess := range c.store.ListSessionsByTeam(t.Workspace, t.Name) {
		if sess.Generation == t.Generation && sess.State.CountsAsAlive() {
			generation = t.Generation
		}
	}
	events.Emit(c.Events, events.Event{
		Kind:      events.KindShiftCompleted,
		Severity:  events.SeverityWarning,
		Workspace: t.Workspace,
		Team:      t.Name,
		Message:   fmt.Sprintf("no role is left to shift; gen %d stands", generation),
	})
	c.storeShift(t, generation, api.ShiftState{})
}

func (c *Controller) storeShift(t *api.Team, generation int64, shift api.ShiftState) {
	if err := c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
		live.Generation, live.Shift = generation, shift
		return nil
	}); err != nil {
		log.Printf("shift: %s: store the shift: %v", t.Key(), err)
		return
	}
	t.Generation, t.Shift = generation, shift
}

// leaveOutRole drops a role refused at its launch: its old seats stay, the
// successors this shift made for it are removed, and the shift goes on. Where
// the old seats alive no longer make the wanted count, that many successors are
// kept in their place.
func (c *Controller) leaveOutRole(t *api.Team, role *api.Role) {
	successors := c.store.ListSessionsByTeamRoleGeneration(t.Workspace, t.Name, role.Name, t.Generation)
	old := aliveSessions(withoutRetiring(t, sessionsOutsideGeneration(
		c.store.ListSessionsByTeamRole(t.Workspace, t.Name, role.Name), t.Generation)))
	short := t.DesiredReplicas(role) - len(old)
	live := aliveSessions(successors)
	sortNewestFirst(live)
	keep := map[string]bool{}
	for i := len(live) - 1; i >= 0 && len(keep) < short; i-- {
		keep[live[i].Key()] = true
	}
	for _, sess := range successors {
		if keep[sess.Key()] {
			continue
		}
		if err := c.sessMgr.Delete(sess.Key()); err != nil {
			log.Printf("shift: delete successor %s of a refused role: %v", sess.Key(), err)
		}
	}
	c.reportCheckRefusals(t)
	c.sayLeftOut(t, role.Name)
	// Taken off the shift's roles, not stepped over: a role stepped over
	// counts as carried, and its repairs would take the new generation.
	next := t.Shift
	next.Roles = slices.DeleteFunc(slices.Clone(next.Roles), func(name string) bool { return name == role.Name })
	next.Phase = api.ShiftLaunching
	// With no role left and none carried, the shift ends where it began.
	if len(next.Roles) == 0 {
		c.endWithNoRole(t)
		return
	}
	c.storeShift(t, t.Generation, next)
}

var refusalTook = regexp.MustCompile(` after [0-9][0-9.hmsµn]*`)

// refusalCause is a refusal's reason without what differs between two runs of
// one failing check: the hold's ending and the time the check took.
func refusalCause(why string) string {
	why, _, _ = strings.Cut(why, "; held until")
	return refusalTook.ReplaceAllString(why, "")
}

// reportCheckRefusals tells the team's supervisor of each cause that refuses a
// role a start. The message names every role the cause refuses, and is sent
// again only when a role it has not named joins. The refusal's event is raised
// where the start is refused; with no bus, no supervisor role, or the
// supervisor itself refused, the event is all there is.
func (c *Controller) reportCheckRefusals(t *api.Team) {
	if c.Publisher == nil || !hasSupervisorRole(t) || !addressable.MatchString(t.Workspace) || !addressable.MatchString(t.Name) {
		return
	}
	var causes []string
	roles, whys := map[string][]string{}, map[string]string{}
	for _, role := range t.Roles {
		why, ok := c.sessMgr.StandingRefusal(t.Workspace + "/" + t.Name + "/" + role.Name)
		if !ok || role.Name == supervisorRoleName {
			continue
		}
		key := t.Key() + "\x00" + refusalCause(why)
		if roles[key] == nil {
			causes = append(causes, key)
			whys[key] = why
		}
		roles[key] = append(roles[key], role.Name)
	}
	if c.checkReported == nil {
		c.checkReported = map[string]map[string]bool{}
	}
	for _, key := range causes {
		told, now, joined := c.checkReported[key], map[string]bool{}, false
		for _, name := range roles[key] {
			now[name] = true
			joined = joined || !told[name]
		}
		c.checkReported[key] = now
		if joined {
			c.publishCheckRefusal(t, roles[key], whys[key])
		}
	}
	for key := range c.checkReported {
		if strings.HasPrefix(key, t.Key()+"\x00") && roles[key] == nil {
			delete(c.checkReported, key)
		}
	}
}

// publishCheckRefusal sends the roles one cause refuses, once: a publish that
// fails is logged and not tried again.
func (c *Controller) publishCheckRefusal(t *api.Team, roles []string, why string) {
	now := c.nowUTC()
	id := newULID(now)
	corr := fmt.Sprintf("check-refused/%s/%s/%s", t.Workspace, t.Name, id)
	commands := make([]string, len(roles))
	for i, role := range roles {
		commands[i] = "marvel reset-health " + t.Key() + " --role " + role
	}
	var text string
	if len(roles) == 1 {
		text = fmt.Sprintf("check-refused: role %s in %s is refused a start: %s", roles[0], t.Key(), why)
		// A hold's reason already names the command.
		if !strings.Contains(why, commands[0]+"`") {
			text += "; release it with `" + commands[0] + "`"
		}
	} else {
		text = fmt.Sprintf("check-refused: roles %s in %s are refused a start: %s; release each with `%s`",
			strings.Join(roles, ", "), t.Key(), why, strings.Join(commands, "`, `"))
	}
	env := envelope.Envelope{
		SchemaVersion: 1,
		MessageID:     id,
		CorrelationID: &corr,
		Sender:        envelope.Sender{AgentID: escalationSender, Workspace: t.Workspace},
		Recipient:     envelope.Recipient{Address: fmt.Sprintf("role://%s/%s", t.Name, supervisorRoleName)},
		Performative:  envelope.PerformativeREQUEST,
		Authority:     &envelope.Authority{Strength: envelope.StrengthNone},
		Content:       envelope.Content{Type: envelope.TypeSignal, Data: text},
		SentAt:        now.UTC(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
	defer cancel()
	if err := c.Publisher.PublishRoleInbox(ctx, t.Workspace, t.Name, supervisorRoleName, env, corr); err != nil {
		log.Printf("check refusal: %s roles %s: publish: %v", t.Key(), strings.Join(roles, ", "), err)
	}
}
