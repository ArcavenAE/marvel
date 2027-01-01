package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/spf13/cobra"
)

// busHubKeyCmd is `marvel bus hub-key`: the approved SSH host key of the hub.
func busHubKeyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hub-key",
		Short: "Read, set or clear the approved host key of the bus hub",
		Long: `Read, set or clear the approved host key of the bus hub (bus.hub.host_key).

Setting it approves the hub: while the leaf link is down, marvel gives the
broker any remembered address where the hub shows this key. Read the value on
the hub itself with ` + "`marvel keys host-fingerprint`" + `, never over the network.

The daemon saves the value to its config file and applies it at once, with no
reexec. Changing or clearing it forgets every address the old value proved. It
needs an admin key and works over --cluster.`,
	}
	call := func(cmd *cobra.Command, p daemonrpc.BusHubKeyParams) error {
		params, err := json.Marshal(p)
		if err != nil {
			return err
		}
		resp, err := send(daemonrpc.Request{Method: daemonrpc.MethodBusHubKey, Params: params})
		if err != nil {
			return err
		}
		if resp.Error != "" {
			return fmt.Errorf("%s", resp.Error)
		}
		var out daemonrpc.BusHubKey
		if err := json.Unmarshal(resp.Result, &out); err != nil {
			return fmt.Errorf("decode hub key: %w", err)
		}
		printHubKey(cmd.OutOrStdout(), out)
		return nil
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "get",
		Short: "Print the approved host key of the hub",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return call(cmd, daemonrpc.BusHubKeyParams{Action: "get"})
		},
	})
	var replace string
	set := &cobra.Command{
		Use:   "set <fingerprint>",
		Short: "Approve the hub by its whole SHA256 host key fingerprint",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return call(cmd, daemonrpc.BusHubKeyParams{Action: "set", Fingerprint: args[0], Replace: replace})
		},
	}
	set.Flags().StringVar(&replace, "replace", "", "the value now set, required to change it to a different one")
	cmd.AddCommand(set)
	cmd.AddCommand(&cobra.Command{
		Use:   "unset",
		Short: "Clear the approved host key of the hub",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return call(cmd, daemonrpc.BusHubKeyParams{Action: "unset"})
		},
	})
	return cmd
}

func printHubKey(w io.Writer, k daemonrpc.BusHubKey) {
	if k.Fingerprint == "" {
		_, _ = fmt.Fprintln(w, "not set")
		return
	}
	_, _ = fmt.Fprintln(w, k.Fingerprint)
}
