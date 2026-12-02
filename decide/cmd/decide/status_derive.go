package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/chorong-sh/chorong/decide"
)

// statusNow is the clock used by `decide status derive`. Tests replace it.
var statusNow = time.Now

func cmdStatusDerive(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status derive", flag.ContinueOnError)
	fs.SetOutput(stderr)
	agent := fs.String("agent", "", "filter to one agent name")
	writeDir := fs.String("write", "", "write one status file per agent into this directory")
	jsonOut := fs.Bool("json", false, "print derived agent status as JSON")
	if code, stop := stopped(parseFlags(fs, args)); stop {
		return code
	}
	if len(fs.Args()) != 0 {
		return fail(stderr, fmt.Errorf("decide status derive does not take arguments"), 2)
	}
	board, err := openStatus()
	if err != nil {
		return fail(stderr, err, 1)
	}
	stored, err := board.Agents()
	if err != nil {
		return fail(stderr, err, 1)
	}
	led, err := openLedger()
	if err != nil {
		return fail(stderr, err, 1)
	}
	items, err := led.List()
	if err != nil {
		return fail(stderr, err, 1)
	}
	cfg, err := decide.LoadConfig()
	if err != nil {
		return fail(stderr, err, 1)
	}

	now := statusNow()
	var bus []decide.BusAgent
	if cfg.Recipients.Agentbus {
		ctx, cancel := context.WithTimeout(context.Background(), cfg.BusListTimeout())
		if list, berr := decide.ListBusAgents(ctx, agentbusRun, now); berr == nil {
			bus = list
		}
		cancel()
	}
	res := decide.NewNameResolver(cfg, decide.BusRecipientsFromAgents(bus))
	rows := decide.DeriveAgentStatus(stored, items, decide.DeriveAgentOptions{
		Bus:         bus,
		FilterAgent: *agent,
		Resolver:    &res,
		Now:         now,
	})
	if dir := strings.TrimSpace(*writeDir); dir != "" {
		if _, err := decide.WriteDerivedStatusFiles(dir, rows, now); err != nil {
			return fail(stderr, err, 1)
		}
	}
	if *jsonOut {
		return writeJSON(stdout, stderr, rows)
	}
	if err := writeDerivedStatusTable(stdout, rows, now); err != nil {
		return fail(stderr, err, 1)
	}
	return 0
}

func writeDerivedStatusTable(w io.Writer, rows []decide.AgentStatus, now time.Time) error {
	if len(rows) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "AGENT\tSTATE\tSEEN\tDOING\tOPEN\tBLOCKER\tNEXT"); err != nil {
		return fmt.Errorf("write status derive header: %w", err)
	}
	for _, row := range rows {
		seen := "-"
		if !row.UpdatedAt.IsZero() {
			seen = decide.FormatStatusAge(now.Sub(row.UpdatedAt))
		}
		doing := dashIfEmpty(row.Text)
		blocker := dashIfEmpty(decide.FormatDerivedItem(row.Blocker, true))
		next := dashIfEmpty(decide.FormatDerivedItem(row.Next, false))
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n",
			row.Name, dashIfEmpty(row.State), seen, doing, row.OpenCount, blocker, next); err != nil {
			return fmt.Errorf("write status derive row: %w", err)
		}
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("flush status derive table: %w", err)
	}
	return nil
}

func dashIfEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
