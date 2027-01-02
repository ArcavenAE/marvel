package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os/user"

	"github.com/spf13/cobra"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// marvel failover hold, release and clear (I-1104 FO5, design section 2.1).
// Each sends one local request and prints the daemon's answer. A switch here
// can only make a policy less active; turning one on stays an apply.

var failoverMethods = map[string]string{
	"hold":    daemonrpc.MethodFailoverHold,
	"release": daemonrpc.MethodFailoverRelease,
	"clear":   daemonrpc.MethodFailoverClear,
}

func failoverCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "failover",
		Short: "Hold or release an account failover policy or account, or clear its override",
		Long: `Switches for account failover, set by a person on the host (design section 2.1).

hold <workspace/name>    the policy is evaluated and shown, but starts no move
hold --account <name>    no policy moves a scope onto that account
release ...              the same targets, put back
clear <workspace/name>   remove the policy's account override record and end its
                         fault; refused while a move is running, or while one is
                         in a state this release does not know; it changes no
                         hold, policy or seat, and moved roles go back at their
                         next start; a move stopped before any role was shifted
                         shows no commands: leave its override in place; release
                         the hold or enable the policy, and marvel can propose
                         again, subject to the cooldown and the move limit;
                         after a stopped or faulted move, wait until
                         the team's shift or seat replacement has ended, copy the
                         commands the listing shows, then clear, and then run
                         each marvel shift <team> --role <role> of them, one at a
                         time: the policy's roles are
                         back on their first login. That shift asks only the
                         oldest live seat of the role for its handoff and ends
                         the others unasked, so save their work first. Then
                         release or enable the policy if it is held or disabled,
                         and marvel can propose the move again after the cooldown
                         and, with the default limit of one move in a window, not
                         before the recorded reset

hold and release are local only, and an apply never clears a hold.`,
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	for _, verb := range []string{"hold", "release", "clear"} {
		cmd.AddCommand(failoverVerbCmd(verb))
	}
	return cmd
}

func failoverVerbCmd(verb string) *cobra.Command {
	var account string
	use := verb + " <workspace/name>"
	if verb != "clear" {
		use = verb + " <workspace/name> | --account <name>"
	}
	c := &cobra.Command{
		Use:           use,
		Short:         map[string]string{"hold": "Hold a policy, or an account as a target", "release": "Release a hold", "clear": "Clear a policy's account override record"}[verb],
		Args:          cobra.MaximumNArgs(1),
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(cmd *cobra.Command, args []string) error {
			policy := ""
			if len(args) == 1 {
				policy = args[0]
			}
			return runFailover(cmd.OutOrStdout(), verb, policy, account, currentUserName(), send)
		},
	}
	if verb != "clear" {
		c.Flags().StringVar(&account, "account", "", "the account to hold or release as a failover target")
	}
	return c
}

// currentUserName is who a hold is recorded as.
func currentUserName() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "unknown"
}

// runFailover sends one verb (hold, release or clear) for a policy or, for
// hold and release, an account, and prints what the daemon did. A bad target is
// refused before the daemon is called.
func runFailover(out io.Writer, verb, policy, account, by string, call rpcCall) error {
	method, ok := failoverMethods[verb]
	if !ok {
		return fmt.Errorf("failover: unknown verb %q", verb)
	}
	switch {
	case policy != "" && account != "":
		return fmt.Errorf("failover %s: name a policy or an account, not both", verb)
	case policy == "" && account == "":
		return fmt.Errorf("failover %s: name a policy (workspace/name)%s", verb, map[bool]string{true: " or --account", false: ""}[verb != "clear"])
	case account != "" && verb == "clear":
		return fmt.Errorf("failover clear: an override belongs to a policy; name one as workspace/name")
	}
	params, err := json.Marshal(daemonrpc.FailoverParams{Policy: policy, Account: account, By: by})
	if err != nil {
		return err
	}
	resp, err := call(daemonrpc.Request{Method: method, Params: params})
	if err != nil {
		return err
	}
	if err := verbRefusal(resp, "failover "+verb); err != nil {
		return err
	}
	var res struct {
		State string `json:"state"`
	}
	if len(resp.Result) > 0 {
		_ = json.Unmarshal(resp.Result, &res)
	}
	if res.State == "" {
		res.State = verb + " done"
	}
	_, err = fmt.Fprintln(out, res.State)
	return err
}
