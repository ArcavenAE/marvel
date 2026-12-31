package runtime

import "testing"

// A plain command has no harness home of its own, and a sandbox profile's write
// rule needs one (marvel#1741). The generic adapter claims a private home only
// for a launch under a profile.

func genericContext(profile string) *LaunchContext {
	ctx := testContext()
	ctx.Session.Runtime.Name = "any-name"
	ctx.Session.Runtime.Command = "/usr/bin/true"
	ctx.SandboxProfile = profile
	return ctx
}

func TestGenericClaimsAPrivateHomeOnlyUnderAProfile(t *testing.T) {
	t.Parallel()
	a, ok := Adapter(&Generic{}).(SessionHomeAssigner)
	if !ok {
		t.Fatal("generic is not a SessionHomeAssigner, so a profiled plain command has no home to state")
	}
	if _, want := a.SessionHome(genericContext("")); want {
		t.Error("a plain command with no profile must keep the operator's home")
	}
	spec, want := a.SessionHome(genericContext("/state/p.sb"))
	if !want {
		t.Fatal("a plain command under a profile was given no private home")
	}
	if spec.EnvVar != "MARVEL_SEAT_HOME" {
		t.Errorf("EnvVar = %q, want MARVEL_SEAT_HOME", spec.EnvVar)
	}
	if spec.Source != "" || len(spec.LinkIn) != 0 || spec.Seed != nil || spec.PerLogin {
		t.Errorf("marvel must put nothing in the home, got %+v", spec)
	}
}

func TestGenericPrepareNamesThePrivateHome(t *testing.T) {
	t.Parallel()
	ctx := genericContext("/state/p.sb")
	ctx.HarnessHomePath = "/state/homes/abc"
	res, err := (&Generic{}).Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Env["MARVEL_SEAT_HOME"]; got != ctx.HarnessHomePath {
		t.Errorf("MARVEL_SEAT_HOME = %q, want %q", got, ctx.HarnessHomePath)
	}
}

// A profile changes nothing about the home of a harness that already has its
// own rule: claude claims none, and the others keep their own variable.
func TestAProfileLeavesTheOtherHarnessHomesAlone(t *testing.T) {
	t.Parallel()
	if _, claims := Adapter(&Claude{}).(SessionHomeAssigner); claims {
		t.Error("claude claims a relocatable session home")
	}
	for _, a := range []Adapter{&Codex{}, &Goose{}, &OpenCode{}} {
		h := a.(SessionHomeAssigner)
		ctx := testContext()
		ctx.Session.Runtime.Name = a.Name()
		ctx.Session.Runtime.Command = a.Name()
		plain, plainWant := h.SessionHome(ctx)
		ctx.SandboxProfile = "/state/p.sb"
		profiled, profiledWant := h.SessionHome(ctx)
		if plainWant != profiledWant || plain.EnvVar != profiled.EnvVar || plain.Source != profiled.Source {
			t.Errorf("%s: a profile changed its home: %q/%v to %q/%v", a.Name(), plain.EnvVar, plainWant, profiled.EnvVar, profiledWant)
		}
		if profiled.EnvVar == "MARVEL_SEAT_HOME" {
			t.Errorf("%s took the plain command's home variable", a.Name())
		}
	}
}

// A manifest env that names MARVEL_SEAT_HOME loses to the home marvel made, as
// with the other harness home variables, so the variable and SESSION_DIR name
// one directory. With no home made, the manifest's value is passed through.
func TestGenericPrivateHomeWinsOverTheRoleEnv(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ made, want string }{
		{"/state/homes/abc", "/state/homes/abc"},
		{"", "/from/the/manifest"},
	} {
		ctx := genericContext("/state/p.sb")
		ctx.Session.Runtime.Env = map[string]string{"MARVEL_SEAT_HOME": "/from/the/manifest"}
		ctx.HarnessHomePath = c.made
		res, err := (&Generic{}).Prepare(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Env["MARVEL_SEAT_HOME"]; got != c.want {
			t.Errorf("home %q: MARVEL_SEAT_HOME = %q, want %q", c.made, got, c.want)
		}
	}
}
