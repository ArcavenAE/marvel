package daemon

import (
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/team"
)

// roleStepper is the team controller's role step (internal/team).
type roleStepper interface {
	AskRoleHandoffs(teamKey, role string) error
	RoleHandoffsOf(teamKey, role string) team.RoleHandoffs
	ShiftAskedRole(teamKey, role string) error
	DropRoleHandoffs(teamKey, role string) error
}

// failoverProposal is a policy's current proposal to fail over.
type failoverProposal struct {
	Policy   api.Failover
	From, To string
	Why      string
	ResetsAt time.Time
}

// failoverRunner carries out moves. on is the host switch.
type failoverRunner struct {
	store  *api.Store
	teams  roleStepper
	events *events.Ring
	on     bool
}

func (r *failoverRunner) tick(proposals []failoverProposal, now time.Time) {}
