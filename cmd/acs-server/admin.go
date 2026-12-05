package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/thpiron/ai-context-share/internal/envelope"
	"github.com/thpiron/ai-context-share/internal/store"
)

const agentsUsage = `usage:
  acs-server agents list   [-db DSN] [-json]
  acs-server agents delete [-db DSN] <agent_id>...
  acs-server agents purge  [-db DSN] [-idle 90d] [-dry-run]

Operator commands that act directly on the database. Agents can delete
themselves with "acs unregister". delete and purge also delete every message
in the agents' inboxes. purge deletes agents that haven't signed a request
for -idle (default: ACS_AGENT_MAX_IDLE, else 90d); the server already does
this every minute unless ACS_AGENT_MAX_IDLE=0.
`

// agentsCmd runs "acs-server agents ..." and returns the exit code.
func agentsCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "list" && args[0] != "delete" && args[0] != "purge") {
		fmt.Fprint(stderr, agentsUsage)
		return 2
	}
	fs := flag.NewFlagSet("agents "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, agentsUsage) }
	dsn := fs.String("db", env("ACS_DB", "sqlite://acs.db"), "database (ACS_DB)")
	asJSON := fs.Bool("json", false, "JSON output (list)")
	idle, err := parseDays(env("ACS_AGENT_MAX_IDLE", "90d"))
	if err != nil {
		fmt.Fprintln(stderr, "acs-server: ACS_AGENT_MAX_IDLE:", err)
		return 2
	}
	fs.Var(days{&idle}, "idle", "purge: idle time, e.g. 90d or 2160h")
	dryRun := fs.Bool("dry-run", false, "purge: only list the agents that would be deleted")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := store.Open(ctx, *dsn)
	if err != nil {
		fmt.Fprintln(stderr, "acs-server:", err)
		return 1
	}
	defer st.Close()

	switch args[0] {
	case "list":
		list, err := st.ListAgents(ctx, time.Now())
		if err != nil {
			fmt.Fprintln(stderr, "acs-server:", err)
			return 1
		}
		if *asJSON {
			if list == nil {
				list = []store.AgentSummary{}
			}
			_ = json.NewEncoder(stdout).Encode(list)
			return 0
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "AGENT ID\tREGISTERED\tLAST USED\tUNREAD MESSAGES")
		for _, a := range list {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\n", a.ID, a.CreatedAt.UTC().Format(time.RFC3339), a.LastUsedAt.UTC().Format(time.RFC3339), a.Messages)
		}
		tw.Flush()
		return 0
	case "purge":
		if idle <= 0 {
			fmt.Fprintln(stderr, "acs-server: purge needs -idle > 0")
			return 2
		}
		before := time.Now().Add(-idle)
		if *dryRun {
			list, err := st.ListAgents(ctx, time.Now())
			if err != nil {
				fmt.Fprintln(stderr, "acs-server:", err)
				return 1
			}
			n := 0
			for _, a := range list {
				if a.LastUsedAt.Before(before) {
					fmt.Fprintf(stdout, "would delete %s (last used %s, %d messages)\n", a.ID, a.LastUsedAt.UTC().Format(time.RFC3339), a.Messages)
					n++
				}
			}
			fmt.Fprintf(stdout, "%d agents idle for more than %s\n", n, days{&idle})
			return 0
		}
		agents, msgs, err := st.PurgeIdleAgents(ctx, before)
		if err != nil {
			fmt.Fprintln(stderr, "acs-server:", err)
			return 1
		}
		fmt.Fprintf(stdout, "deleted %d agents idle for more than %s (%d messages)\n", agents, days{&idle}, msgs)
		return 0
	default: // delete
		if fs.NArg() == 0 {
			fmt.Fprint(stderr, agentsUsage)
			return 2
		}
		code := 0
		for _, id := range fs.Args() {
			if !envelope.ValidAgentID(id) {
				fmt.Fprintf(stderr, "%s: not a valid agent id\n", id)
				code = 1
				continue
			}
			n, err := st.DeleteAgent(ctx, id)
			switch {
			case errors.Is(err, store.ErrNotFound):
				fmt.Fprintf(stderr, "%s: no such agent\n", id)
				code = 1
			case err != nil:
				fmt.Fprintf(stderr, "%s: %v\n", id, err)
				code = 1
			default:
				fmt.Fprintf(stdout, "deleted %s (%d messages)\n", id, n)
			}
		}
		return code
	}
}
