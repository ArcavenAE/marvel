package main

import (
	"io"

	"github.com/spf13/cobra"
)

// marvel failover hold, release and clear (I-1104 FO5, design section 2.1).
// Declaration-only stubs for the red tests.

func failoverCmd() *cobra.Command { return &cobra.Command{Use: "failover"} }

// runFailover sends one verb (hold, release or clear) for a policy or, for
// hold and release, an account, and prints what the daemon did.
func runFailover(out io.Writer, verb, policy, account, by string, call rpcCall) error { return nil }
