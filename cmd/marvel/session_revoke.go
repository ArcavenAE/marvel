package main

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/arcavenae/marvel/internal/daemonrpc"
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

A role with a heartbeat healthcheck sees those beats stop, and its restart
policy acts on the seat.`,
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

// revokeNotice is what `marvel session revoke` prints after a revoke.
func revokeNotice(r daemonrpc.SessionRevokeResult) string {
	return fmt.Sprintf(`revoked the heartbeat token of session/%s at %s; the session keeps running%s
every daemon call the seat makes with that token is now refused, handoff put included
to replace the seat: marvel shift %s --session %s --no-handoff
a role with a heartbeat healthcheck now misses this seat's beats, and its restart policy acts on it
`, r.SessionKey, r.IssuedAt.UTC().Format(time.RFC3339), actedOn(), r.Team, r.SessionKey)
}
