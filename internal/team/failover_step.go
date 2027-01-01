package team

// Red-test stub (aae-orc-4kpzt): declarations only, so the tests compile.
// Every function does nothing.

// RoleHandoffs is where the handoffs asked of a role's seats stand, by session
// key.
type RoleHandoffs struct{ Written, Missing, Waiting []string }

// AskRoleHandoffs asks every live seat of the role for a handoff, without
// shifting.
func (c *Controller) AskRoleHandoffs(teamKey, role string) error { return nil }

// RoleHandoffsOf reports the asked handoffs of a role.
func (c *Controller) RoleHandoffsOf(teamKey, role string) RoleHandoffs { return RoleHandoffs{} }

// ShiftAskedRole shifts the role once every asked handoff is written.
func (c *Controller) ShiftAskedRole(teamKey, role string) error { return nil }

// DropRoleHandoffs drops the handoffs asked of a role's seats.
func (c *Controller) DropRoleHandoffs(teamKey, role string) error { return nil }
