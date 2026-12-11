package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/arcavenae/marvel/internal/api"
)

// printFailovers renders `marvel get failovers`: one row per stored policy
// (I-1076 FO3). MODE is disabled, dry-run or enabled. Nothing evaluates a
// policy yet, so the columns are what the manifest said, with the defaults
// filled in; later tickets add the columns that need a decision.
func printFailovers(data json.RawMessage) error {
	var policies []api.Failover
	if err := json.Unmarshal(data, &policies); err != nil {
		return err
	}
	var tally undrawTally
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "POLICY\tSCOPE\tMODE\tACCOUNTS\tACTION\n")
	for _, p := range policies {
		scope := tally.key(p.Workspace) + "/" + tally.key(p.Team)
		if len(p.Roles) > 0 {
			roles := make([]string, len(p.Roles))
			for i, r := range p.Roles {
				roles[i] = tally.key(r)
			}
			scope += ":" + strings.Join(roles, ",")
		}
		accounts := make([]string, len(p.Accounts))
		for i, a := range p.Accounts {
			accounts[i] = tally.key(a)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", tally.key(p.Name), scope, tally.draw(p.Status()), strings.Join(accounts, ","), tally.draw(p.Action))
	}
	return flushWithNote(w, os.Stdout, &tally)
}
