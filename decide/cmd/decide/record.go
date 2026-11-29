package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/decide"
)

func cmdRecord(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "import":
			return cmdRecordImport(args[1:], stdout, stderr)
		case "digest":
			return cmdRecordDigest(args[1:], stdout, stderr)
		}
	}
	return cmdRecordCreate(args, stdout, stderr)
}

func cmdRecordCreate(args []string, stdout, stderr io.Writer) int {
	args = hoistFlags(args, map[string]bool{
		"asker":       true,
		"manager":     true,
		"question":    true,
		"decision":    true,
		"cite":        true,
		"topic":       true,
		"notify-pane": true,
	})
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asker := fs.String("asker", "", "asking agent name (required)")
	manager := fs.String("manager", "", "managing agent name (default: caller)")
	question := fs.String("question", "", "question decided (required)")
	decision := fs.String("decision", "", "decision given (required)")
	notifyPane := fs.String("notify-pane", "", "manager notify target if reopened (default: caller or agentbus:<manager>)")
	jsonOut := fs.Bool("json", false, "print the stored record as JSON")
	var cites stringList
	var topics stringList
	fs.Var(&cites, "cite", "human answer/message cite <item>@<time> (repeatable, required)")
	fs.Var(&topics, "topic", "topic tag (repeatable)")
	if code, stop := stopped(parseFlags(fs, args)); stop {
		return code
	}
	if len(fs.Args()) != 0 {
		return fail(stderr, fmt.Errorf("usage: decide record --asker A --question ... --decision ... --cite <item>@<time> [--cite ...]"), 2)
	}
	cfg, err := decide.LoadConfig()
	if err != nil {
		return fail(stderr, err, 1)
	}
	caller := detectCaller(context.Background())
	mgr := strings.TrimSpace(*manager)
	if mgr == "" {
		mgr = caller.sender
	}
	if mgr == "" {
		return fail(stderr, fmt.Errorf("decide record: cannot determine manager from caller; pass --manager <name>"), 2)
	}
	pane, machine, err := resolveRecordNotifyTarget(*notifyPane, mgr, caller, cfg)
	if err != nil {
		return fail(stderr, err, 1)
	}
	led, err := openLedger()
	if err != nil {
		return fail(stderr, err, 1)
	}
	rec, err := led.CreateRecord(decide.RecordInput{
		Asker:         *asker,
		Manager:       mgr,
		Question:      *question,
		Decision:      *decision,
		Cites:         []string(cites),
		NotifyPane:    pane,
		NotifyMachine: machine,
		Topics:        []string(topics),
	})
	if err != nil {
		return fail(stderr, err, 2)
	}
	if *jsonOut {
		return writeJSON(stdout, stderr, rec)
	}
	fmt.Fprintln(stdout, rec.ID)
	return 0
}

func resolveRecordNotifyTarget(explicit, manager string, caller callerEnv, cfg decide.Config) (pane, machine string, err error) {
	tmp := decide.Item{NotifyPane: strings.TrimSpace(explicit)}
	if err := notifyHubCaller(&tmp); err != nil {
		return "", "", err
	}
	if tmp.NotifyPane != "" {
		return tmp.NotifyPane, tmp.NotifyMachine, nil
	}
	if len(caller.busNames) > 0 && slices.Contains(caller.busNames, manager) {
		return decide.BusPanePrefix + manager, "", nil
	}
	if caller.defaultTarget.Scheme == decide.SchemeHerdr && caller.defaultTarget.Address != "" {
		return caller.defaultTarget.Address, caller.defaultTarget.Machine, nil
	}
	if tg, ok := decide.FindTarget(cfg.Targets, manager); ok {
		return tg.TargetPane(), "", nil
	}
	return decide.BusPanePrefix + manager, "", nil
}

func cmdRecordImport(args []string, stdout, stderr io.Writer) int {
	args = hoistFlags(args, map[string]bool{"manager": true})
	fs := flag.NewFlagSet("record import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	manager := fs.String("manager", "", "managing agent name for imported records (required)")
	jsonOut := fs.Bool("json", false, "print import summary as JSON")
	if code, stop := stopped(parseFlags(fs, args)); stop {
		return code
	}
	if strings.TrimSpace(*manager) == "" {
		return fail(stderr, fmt.Errorf("decide record import requires --manager <name>"), 2)
	}
	path, err := oneArg(fs.Args(), "file")
	if err != nil {
		return fail(stderr, fmt.Errorf("usage: decide record import --manager <name> <file>"), 2)
	}
	var reader io.Reader
	if path == "-" {
		reader = textStdin()
	} else {
		f, oerr := os.Open(path) //nolint:gosec // user-specified import file path
		if oerr != nil {
			return fail(stderr, fmt.Errorf("open record import file: %w", oerr), 1)
		}
		defer f.Close()
		reader = f
	}
	cfg, err := decide.LoadConfig()
	if err != nil {
		return fail(stderr, err, 1)
	}
	led, err := openLedger()
	if err != nil {
		return fail(stderr, err, 1)
	}
	res, err := led.ImportRecords(reader, *manager, cfg)
	if err != nil {
		return fail(stderr, err, 1)
	}
	if *jsonOut {
		return writeJSON(stdout, stderr, res)
	}
	for _, rec := range res.Imported {
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", rec.ID, rec.CreatedAt.UTC().Format(time.RFC3339), rec.Question)
	}
	for _, sk := range res.Skipped {
		fmt.Fprintf(stderr, "decide record import: skipped line %d: %s\n", sk.Line, sk.Reason)
	}
	return 0
}

func cmdRecordDigest(args []string, stdout, stderr io.Writer) int {
	args = hoistFlags(args, map[string]bool{"date": true, "now": true})
	fs := flag.NewFlagSet("record digest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dateRaw := fs.String("date", "", "target YYYY-MM-DD date to summarize (default: yesterday if past digest.time)")
	nowRaw := fs.String("now", "", "override current RFC3339 time (for testing or scheduled runs)")
	jsonOut := fs.Bool("json", false, "print the created digest note as JSON (or null if none)")
	if code, stop := stopped(parseFlags(fs, args)); stop {
		return code
	}
	if len(fs.Args()) != 0 {
		return fail(stderr, fmt.Errorf("decide record digest takes no positional arguments"), 2)
	}
	now := time.Now()
	if strings.TrimSpace(*nowRaw) != "" {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(*nowRaw))
		if err != nil {
			return fail(stderr, fmt.Errorf("decide record digest --now %q must be RFC3339", *nowRaw), 2)
		}
		now = parsed
	}
	led, err := openLedger()
	if err != nil {
		return fail(stderr, err, 1)
	}
	var note decide.Item
	var created bool
	if strings.TrimSpace(*dateRaw) != "" {
		targetDate, perr := time.ParseInLocation(time.DateOnly, strings.TrimSpace(*dateRaw), now.Location())
		if perr != nil {
			return fail(stderr, fmt.Errorf("decide record digest --date %q must be YYYY-MM-DD", *dateRaw), 2)
		}
		note, created, err = led.CreateDailyDigestForDate(targetDate, now)
	} else {
		note, created, err = led.EnsureDailyDigest(now)
	}
	if err != nil {
		return fail(stderr, err, 1)
	}
	if *jsonOut {
		if !created {
			return writeJSON(stdout, stderr, nil)
		}
		return writeJSON(stdout, stderr, note)
	}
	if created {
		fmt.Fprintln(stdout, note.ID)
	}
	return 0
}
