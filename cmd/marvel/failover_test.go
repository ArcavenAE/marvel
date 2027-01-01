package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// The marvel failover verbs (I-1104 FO5, design section 2.1) send one local
// request each and print the daemon's answer. They carry who asked.

type failoverFake struct {
	calls []daemonrpc.Request
	err   string
}

func (f *failoverFake) call(req daemonrpc.Request) (*daemonrpc.Response, error) {
	f.calls = append(f.calls, req)
	if f.err != "" {
		return &daemonrpc.Response{Error: f.err}, nil
	}
	return &daemonrpc.Response{Result: json.RawMessage(`{}`)}, nil
}

func sentParams(t *testing.T, req daemonrpc.Request) daemonrpc.FailoverParams {
	t.Helper()
	var p daemonrpc.FailoverParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFailoverVerbsSendTheirMethodWithPolicyOrAccountAndWho(t *testing.T) {
	for _, tc := range []struct {
		verb, policy, account, method string
	}{
		{"hold", "demo/alpha", "", daemonrpc.MethodFailoverHold},
		{"release", "demo/alpha", "", daemonrpc.MethodFailoverRelease},
		{"clear", "demo/alpha", "", daemonrpc.MethodFailoverClear},
		{"hold", "", "ultra-b", daemonrpc.MethodFailoverHold},
		{"release", "", "ultra-b", daemonrpc.MethodFailoverRelease},
	} {
		f := &failoverFake{}
		var out bytes.Buffer
		if err := runFailover(&out, tc.verb, tc.policy, tc.account, "mike", f.call); err != nil {
			t.Errorf("%s %s%s: %v", tc.verb, tc.policy, tc.account, err)
			continue
		}
		if len(f.calls) != 1 || f.calls[0].Method != tc.method {
			t.Errorf("%s %s%s sent %+v, want one %s", tc.verb, tc.policy, tc.account, f.calls, tc.method)
			continue
		}
		p := sentParams(t, f.calls[0])
		if p.Policy != tc.policy || p.Account != tc.account || p.By != "mike" {
			t.Errorf("%s params = %+v", tc.verb, p)
		}
		if out.Len() == 0 {
			t.Errorf("%s printed nothing", tc.verb)
		}
	}
}

func TestFailoverVerbsRefuseABadTargetBeforeCalling(t *testing.T) {
	for _, tc := range []struct{ verb, policy, account string }{
		{"hold", "", ""},
		{"hold", "demo/alpha", "ultra-b"},
		{"clear", "", ""},
		{"clear", "", "ultra-b"},
		{"bogus", "demo/alpha", ""},
	} {
		f := &failoverFake{}
		if err := runFailover(&bytes.Buffer{}, tc.verb, tc.policy, tc.account, "mike", f.call); err == nil {
			t.Errorf("%s %q %q: no error", tc.verb, tc.policy, tc.account)
		}
		if len(f.calls) != 0 {
			t.Errorf("%s %q %q reached the daemon: %+v", tc.verb, tc.policy, tc.account, f.calls)
		}
	}
}

func TestFailoverVerbsReturnTheDaemonsRefusal(t *testing.T) {
	f := &failoverFake{err: "failover release: demo/alpha is not held"}
	err := runFailover(&bytes.Buffer{}, "release", "demo/alpha", "", "mike", f.call)
	if err == nil || !strings.Contains(err.Error(), "is not held") {
		t.Errorf("error = %v, want the daemon's text", err)
	}
}

func TestTheFailoverCommandHasTheThreeVerbs(t *testing.T) {
	cmd := failoverCmd()
	got := map[string]bool{}
	for _, c := range cmd.Commands() {
		got[c.Name()] = true
	}
	for _, v := range []string{"hold", "release", "clear"} {
		if !got[v] {
			t.Errorf("marvel failover has no %q", v)
		}
	}
	for _, c := range cmd.Commands() {
		hasAccount := c.Flags().Lookup("account") != nil
		switch c.Name() {
		case "hold", "release":
			if !hasAccount {
				t.Errorf("failover %s has no --account", c.Name())
			}
		case "clear":
			if hasAccount {
				t.Error("failover clear has --account: an override belongs to a policy")
			}
		}
	}
}

func TestTheClearHelpSaysItEndsAFaultAndRefusesARunningMove(t *testing.T) {
	long := failoverCmd().Long
	for _, want := range []string{"fault", "running"} {
		if !strings.Contains(long, want) {
			t.Errorf("failover help does not say %q:\n%s", want, long)
		}
	}
}

func TestTheClearHelpSaysItRefusesAnUnknownState(t *testing.T) {
	if long := failoverCmd().Long; !strings.Contains(long, "does not know") {
		t.Errorf("failover help does not say clear refuses an unknown state:\n%s", long)
	}
}
