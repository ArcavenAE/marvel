package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/paths"
)

func sessionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "session",
		Short: "Act on one session",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "revoke <session-key>",
		Short: "Revoke a session's heartbeat token",
		Long: `Revoke one session's heartbeat token.

From then on every daemon call the seat makes with that token is refused: its
heartbeats, bus beats and account calls, broker.token, run-sandboxed and
handoff put. The session keeps running and no new token reaches it. Replace it
with marvel shift --no-handoff, since the seat can no longer send a handoff.
The broker tokens the seat already holds last until their own end, so replace
the seat promptly.

A role with a heartbeat healthcheck sees those beats stop, and its restart
policy acts on the seat.

A local call is served only when the daemon classes it as outside its seats
and children; a plain terminal on its computer is the usual way. An admin
key may use the remote path. The daemon refuses a local caller it classes as
inside a seat, detached from one, started by the daemon, or unknown. The
class guards against a revoke made by mistake; it is not an access control
between programs of the same user.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			params, err := json.Marshal(daemonrpc.SessionRevokeParams{SessionKey: args[0]})
			if err != nil {
				return err
			}
			resp, err := send(daemonrpc.Request{Method: daemonrpc.MethodSessionRevoke, Params: params})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			var out daemonrpc.SessionRevokeResult
			if err := json.Unmarshal(resp.Result, &out); err != nil {
				return fmt.Errorf("read the revoke result: %w", err)
			}
			_, err = fmt.Fprint(cmd.OutOrStdout(), revokeNotice(out))
			return err
		},
	})
	return cmd
}

// revokeNotice is what `marvel session revoke` prints after a revoke. It says
// only what holds for the record the daemon answered with.
func revokeNotice(r daemonrpc.SessionRevokeResult) string {
	var b strings.Builder
	state := "the session keeps running"
	if r.State != "running" {
		state = "the session is " + r.State
	}
	if r.State == "" {
		state = "its state was not reported"
	}
	fmt.Fprintf(&b, "revoked the heartbeat token of session/%s at %s; %s%s\n",
		r.SessionKey, r.IssuedAt.UTC().Format(time.RFC3339), state, actedOn())
	b.WriteString("every daemon call the seat makes with that token is now refused, handoff put included\n")
	b.WriteString("broker tokens the seat already holds last until their own end")
	if r.NoReplace == "" {
		b.WriteString(", so replace the seat promptly\n")
		if target, err := targetFlags(); err != nil {
			fmt.Fprintf(&b, "replacement command not printed: %v; issue shift with the original target and home environment\n", err)
		} else {
			fmt.Fprintf(&b, "to replace the seat: marvel shift %s --session %s --no-handoff%s\n",
				shellArg(r.Team), shellArg(r.SessionKey), target)
		}
	} else {
		fmt.Fprintf(&b, "\nno shift replaces this seat now: %s\n", r.NoReplace)
	}
	switch api.SessionState(r.State) {
	case api.SessionFailed, api.SessionCrashed, api.SessionSucceeded, "ending":
	default:
		b.WriteString("a role with a heartbeat healthcheck now misses this seat's beats, and its restart policy acts on it\n")
	}
	return b.String()
}

// targetFlags preserves explicit target and identity flags and a resolved
// address or cluster name. It includes the marvel home when resolution
// succeeds, and returns an error if that home cannot be given as a flag.
// Implicit SSH authentication is resolved again from the shell running the
// printed command.
func targetFlags() (string, error) {
	flag, value := "", ""
	switch {
	case socketPath != "":
		flag, value = "--socket", socketPath
	case clusterName != "":
		flag, value = "--cluster", clusterName
	default:
		// The environment and the built-in default are this shell's, so the
		// address they gave is printed.
		if addr, _, rung, err := resolveDaemonRung(); err == nil {
			flag, value = "--socket", addr
			if name := clientClusterName(rung); name != "" {
				flag, value = "--cluster", name
			}
		}
	}
	out := ""
	if flag != "" {
		out = " " + flag + " " + shellArg(value)
	}
	// A cluster name is read from the marvel home's config, so include the
	// effective home when it resolves and can be represented in the printed
	// command.
	if layout, err := paths.Default(); err == nil {
		if _, err := paths.ParseHome(layout.Home, "--marvel-home"); err != nil {
			return "", err
		}
		out += " --marvel-home " + shellArg(layout.Home)
	}
	if identityPath != "" {
		out += " --identity " + shellArg(identityPath)
	}
	return out, nil
}

var plainShellArg = regexp.MustCompile(`^[A-Za-z0-9_./:@-]+$`)

// shellArg is s as one shell word.
func shellArg(s string) string {
	if plainShellArg.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
