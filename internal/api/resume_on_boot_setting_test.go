package api

import "testing"

func bp(b bool) *bool { return &b }

// RB4 of docs/design/resume-on-boot.md section 2.5, the one precedence rule: a
// cluster set off is a hard lock; on a cluster that is on, a role's own value
// beats its team's, which beats the default of on.
func TestRoleResumesOnBootPrecedence(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		clusterOn bool
		team      *bool
		role      *bool
		want      bool
	}{
		{"nothing set reads on", true, nil, nil, true},
		{"team off, role unset", true, bp(false), nil, false},
		{"team on, role unset", true, bp(true), nil, true},
		{"team off, role on", true, bp(false), bp(true), true},
		{"team on, role off", true, bp(true), bp(false), false},
		{"team unset, role off", true, nil, bp(false), false},
		{"team unset, role on", true, nil, bp(true), true},
		{"cluster off, nothing set", false, nil, nil, false},
		{"cluster off, team on", false, bp(true), nil, false},
		{"cluster off, role on", false, bp(false), bp(true), false},
	}
	for _, tc := range cases {
		team := &Team{Name: "crew", ResumeOnBoot: tc.team}
		role := &Role{Name: "worker", ResumeOnBoot: tc.role}
		if got := team.RoleResumesOnBoot(role, tc.clusterOn); got != tc.want {
			t.Errorf("%s: RoleResumesOnBoot = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A team resumes when any role does. A team whose roles are all off stays held,
// and a one-role override under an off team makes the team eligible.
func TestTeamResumesOnBootWhenAnyRoleDoes(t *testing.T) {
	t.Parallel()
	mk := func(team *bool, roles ...*bool) *Team {
		tm := &Team{Name: "crew", ResumeOnBoot: team}
		for _, r := range roles {
			tm.Roles = append(tm.Roles, Role{Name: "r", ResumeOnBoot: r})
		}
		return tm
	}
	cases := []struct {
		name      string
		clusterOn bool
		team      *Team
		want      bool
	}{
		{"default on", true, mk(nil, nil, nil), true},
		{"all roles off", true, mk(nil, bp(false), bp(false)), false},
		{"team off, no role overrides", true, mk(bp(false), nil, nil), false},
		{"team off, one role on", true, mk(bp(false), nil, bp(true)), true},
		{"cluster off beats a role on", false, mk(bp(true), bp(true)), false},
	}
	for _, tc := range cases {
		if got := tc.team.ResumesOnBoot(tc.clusterOn); got != tc.want {
			t.Errorf("%s: ResumesOnBoot = %v, want %v", tc.name, got, tc.want)
		}
	}
}

const resumeOnBootManifestYAML = `
workspace:
  name: boot
teams:
  - name: crew
    resume_on_boot: false
    roles:
      - name: nightly
        replicas: 1
        resume_on_boot: true
        runtime:
          command: sleep
          args: ["300"]
      - name: plain
        replicas: 1
        runtime:
          command: sleep
          args: ["300"]
`

// The setting is spec, so apply stores it on the team and on the role, a role
// that sets nothing stays nil, and a re-apply that drops it clears it.
func TestApplyStoresTheResumeOnBootSettings(t *testing.T) {
	t.Parallel()
	m, err := ParseManifestBytes([]byte(resumeOnBootManifestYAML))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	s := NewStore()
	if err := m.ApplyFrom(s, ""); err != nil {
		t.Fatalf("apply: %v", err)
	}
	team, err := s.GetTeam("boot/crew")
	if err != nil {
		t.Fatal(err)
	}
	if team.ResumeOnBoot == nil || *team.ResumeOnBoot {
		t.Errorf("team ResumeOnBoot = %v, want false", team.ResumeOnBoot)
	}
	byName := map[string]*bool{}
	for _, r := range team.Roles {
		byName[r.Name] = r.ResumeOnBoot
	}
	if v := byName["nightly"]; v == nil || !*v {
		t.Errorf("role nightly ResumeOnBoot = %v, want true", v)
	}
	if v := byName["plain"]; v != nil {
		t.Errorf("role plain ResumeOnBoot = %v, want nil (unset)", *v)
	}
}

func TestReapplyWithoutTheResumeOnBootSettingClearsIt(t *testing.T) {
	t.Parallel()
	s := NewStore()
	m, err := ParseManifestBytes([]byte(resumeOnBootManifestYAML))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ApplyFrom(s, ""); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	if team, _ := s.GetTeam("boot/crew"); team.ResumeOnBoot == nil {
		t.Fatalf("first apply did not store the team setting, so a clear cannot be shown")
	}
	plain := `
workspace:
  name: boot
teams:
  - name: crew
    roles:
      - name: nightly
        replicas: 1
        runtime:
          command: sleep
          args: ["300"]
`
	m2, err := ParseManifestBytes([]byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	if err := m2.ApplyFrom(s, ""); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	team, _ := s.GetTeam("boot/crew")
	if team.ResumeOnBoot != nil {
		t.Errorf("team ResumeOnBoot after a re-apply without it = %v, want nil", *team.ResumeOnBoot)
	}
	if len(team.Roles) == 1 && team.Roles[0].ResumeOnBoot != nil {
		t.Errorf("role ResumeOnBoot after a re-apply without it = %v, want nil", *team.Roles[0].ResumeOnBoot)
	}
}
