package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

func TestDoctorNamesAHeldRoleAndItsUnknownKey(t *testing.T) {
	var out bytes.Buffer
	checkHeldRoles(&doctorReport{w: &out}, doctorInput{Teams: func() ([]api.Team, error) {
		return []api.Team{{Name: "crew", Workspace: "ws", Roles: []api.Role{
			{Name: "new", Held: "unknown key", UnknownKeys: []string{"Library"}},
			{Name: "plain"},
		}}}, nil
	}})
	for _, want := range []string{"ws/crew", "new", "Library"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("doctor wrote %q, want %s named", out.String(), want)
		}
	}
	if strings.Contains(out.String(), "plain") {
		t.Errorf("doctor wrote %q, names a role that is not held", out.String())
	}
}

func TestDoctorNamesATeamAndItsUnknownKeys(t *testing.T) {
	var out bytes.Buffer
	checkHeldRoles(&doctorReport{w: &out}, doctorInput{Teams: func() ([]api.Team, error) {
		return []api.Team{{Name: "crew", Workspace: "ws", UnknownKeys: []string{"Company", "Budget.MaxSpice"}}}, nil
	}})
	for _, want := range []string{"ws/crew", "Company", "Budget.MaxSpice"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("doctor wrote %q, want %s named", out.String(), want)
		}
	}
}
