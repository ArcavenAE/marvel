package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// printFailovers renders `marvel get failovers`: one row per stored policy
// (I-1076 FO3, FO4). MODE is disabled, dry-run or enabled. ON, DECISION,
// READING and PROPOSED come from the daemon's last evaluation and are dashes
// without one. A policy's last move is listed under the table with the account
// each of its roles is on.
func printFailovers(data json.RawMessage) error {
	var policies []api.FailoverView
	if err := json.Unmarshal(data, &policies); err != nil {
		return err
	}
	var tally undrawTally
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "POLICY\tSCOPE\tMODE\tHOLD\tON\tDECISION\tREADING\tPROPOSED\tACCOUNTS\tACTION\n")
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
		on, decision, reading, proposed := evaluationCells(p.Evaluation, &tally)
		switch {
		case p.OwedLines == 1:
			decision += " (1 line owed)"
		case p.OwedLines > 1:
			decision += fmt.Sprintf(" (%d lines owed)", p.OwedLines)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", tally.key(p.Name), scope, tally.draw(p.Status()), holdCell(p, &tally), on, decision, reading, proposed, strings.Join(accounts, ","), tally.draw(p.Action))
	}
	for _, p := range policies {
		if p.Move == nil {
			continue
		}
		// Once cleared, where the move left the roles and the way back are old.
		if p.MoveCleared {
			ended := ""
			if !p.Move.EndedAt.IsZero() {
				ended = ", ended " + p.Move.EndedAt.UTC().Format(time.RFC3339)
			}
			_, _ = fmt.Fprintf(w, "%s: last move %s%s\n", tally.key(p.Name), tally.draw(p.Move.State), ended)
			continue
		}
		// A stopped or faulted move's detail already says where each role is.
		said := p.Move.Detail
		if said == "" {
			said = p.Move.Placed()
		}
		_, _ = fmt.Fprintf(w, "%s: last move %s: %s\n", tally.key(p.Name), tally.draw(p.Move.State), tally.draw(said))
	}
	return flushWithNote(w, os.Stdout, &tally)
}

// evaluationCells are ON, DECISION, READING (percent and its age at the
// evaluation) and PROPOSED (since when).
func evaluationCells(e *api.FailoverEvaluation, tally *undrawTally) (on, decision, reading, proposed string) {
	on, decision, reading, proposed = "-", "-", "-", "-"
	if e == nil {
		return on, decision, reading, proposed
	}
	if e.On != "" {
		on = tally.key(e.On)
	}
	decision = tally.draw(e.Decision)
	if e.Percent != nil {
		reading = fmt.Sprintf("%.0f%% %s", *e.Percent, shortAge(e.At.Sub(e.ReadAt)))
	}
	if !e.ProposedSince.IsZero() {
		proposed = e.ProposedSince.UTC().Format(time.RFC3339)
	}
	return on, decision, reading, proposed
}

// shortAge is a reading's age in the largest whole unit: 40s, 3m, 2h.
func shortAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(0, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
}

// holdCell is the HOLD column: who holds the policy and when, then each held
// account it lists as account:who@when. A dash when nothing is held.
func holdCell(p api.FailoverView, tally *undrawTally) string {
	var parts []string
	if p.Hold != nil {
		parts = append(parts, tally.draw(p.Hold.By)+"@"+p.Hold.At.UTC().Format(time.RFC3339))
	}
	for _, h := range p.HeldAccounts {
		parts = append(parts, tally.key(h.Name)+":"+tally.draw(h.By)+"@"+h.At.UTC().Format(time.RFC3339))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ",")
}
