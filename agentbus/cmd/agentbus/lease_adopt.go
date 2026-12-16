package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/chorong-sh/chorong/agentbus/internal/checkout"
	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
	"github.com/chorong-sh/chorong/agentbus/internal/lease"
)

// listProcs lists processes for adopt's process check. Tests swap it.
var listProcs = checkout.ListProcs

// leaseAdopt runs adopt on the checkout's machine: the daemon confirms
// the caller is the adopter (or the user) and names the backup ref; a
// process still working in the checkout refuses adopt unless --force;
// the leftovers are saved to the backup ref before anything is cleaned;
// then the checkout is cleaned, switched to the default branch and
// pulled, and the daemon marks it held. Any failure before the end
// leaves the lease needs-adopt with the caller.
func leaseAdopt(ctx context.Context, f leaseFlags, largs lease.Args, env []string, stdout, stderr io.Writer) int {
	const stays = "the lease stays needs-adopt with you"
	root := checkoutRoot(largs.Checkout)
	call := leaseCaller(ctx, "adopt", &largs, env, stderr)
	begun, ok := call("lease-adopt-begin")
	if !ok {
		return 1
	}
	cfg, err := hubSettings(env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus lease adopt: %s\n", err)
		return 1
	}
	cfgPath, _ := config.Path(env)
	forced, ok := checkProcs(ctx, root, f.force, cfg.LeaseIgnoreProcs, cfg.LeaseWarnProcs, cfgPath, stderr)
	if !ok {
		fmt.Fprintf(stderr, "%s; stop them, rerun with --force, or hand it on with 'agentbus lease release'\n", stays)
		return 1
	}
	header := "lease backup of " + largs.Checkout + " before adopt by " + begun.Caller
	saved, err := checkout.SaveLeftovers(root, begun.Lease.BackupRef, header, env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus lease adopt: %s\nnothing was cleaned; %s\n", err, stays)
		for _, ref := range saved {
			fmt.Fprintf(stderr, "saved so far: %s\n", ref)
		}
		return 1
	}
	if err := checkout.Clean(root, env); err != nil {
		fmt.Fprintf(stderr, "agentbus lease adopt: %s\n%s\n", err, stays)
		return 1
	}
	steps, err := switchAndPull(root, env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus lease adopt: %s\n%s\n", err, stays)
		return 1
	}
	largs.Backups, largs.Forced = saved, forced
	r, ok := call("lease-adopt")
	if !ok {
		return 1
	}
	if f.jsonOut {
		writeJSON(stdout, struct {
			*lease.Reply
			gitSteps
		}{r, steps})
		return 0
	}
	fmt.Fprintf(stdout, "adopted %s on %s\n", largs.Checkout, steps.ToBranch)
	for _, ref := range saved {
		fmt.Fprintf(stdout, "saved leftovers to %s\n", ref)
	}
	if len(saved) == 0 {
		fmt.Fprintln(stdout, "nothing to save; the tree was clean")
	}
	steps.print(stdout)
	return 0
}

// checkProcs refuses when a process other than an ignored program, a
// warn-only program, or the caller's own chain has its working
// directory inside root. Warn-only programs are printed without
// blocking. With force it prints blockers and goes on, returning their
// labels.
func checkProcs(ctx context.Context, root string, force bool, ignore, warn []string, cfgPath string, stderr io.Writer) ([]string, bool) {
	if ignore == nil {
		ignore = checkout.DefaultIgnoreProcs
	}
	procs, err := listProcsFn(ctx)()
	if err != nil {
		fmt.Fprintf(stderr, "agentbus lease adopt: cannot check for processes in %s: %s\n", root, err)
		return nil, force
	}
	blockers, warnings := checkout.PartitionProcs(root, procs, ignore, warn, os.Getpid())
	if len(warnings) > 0 {
		fmt.Fprintf(stderr, "agentbus lease adopt: warning: these processes have their working directory in %s (lease_warn_procs):\n", root)
		for _, p := range warnings {
			fmt.Fprintf(stderr, "  %s\n", p.Label())
		}
	}
	if len(blockers) == 0 {
		return nil, true
	}
	fmt.Fprintf(stderr, "agentbus lease adopt: these processes still have their working directory in %s:\n", root)
	labels := make([]string, len(blockers))
	for i, p := range blockers {
		labels[i] = p.Label()
		fmt.Fprintf(stderr, "  %s\n", labels[i])
	}
	if force {
		fmt.Fprintln(stderr, "going on anyway (--force)")
		return labels, true
	}
	if line := suggestIgnoreProcs(ignore, blockers); line != "" {
		if cfgPath != "" {
			fmt.Fprintf(stderr, "to ignore these, set in %s:\n  %s\n", cfgPath, line)
		} else {
			fmt.Fprintf(stderr, "to ignore these, set:\n  %s\n", line)
		}
	}
	return labels, false
}

// suggestIgnoreProcs formats a lease_ignore_procs config line that
// keeps ignore and appends each unique blocking program name.
func suggestIgnoreProcs(ignore []string, blockers []checkout.Proc) string {
	names := slices.Clone(ignore)
	for _, p := range blockers {
		name := strings.TrimPrefix(p.Name, "-")
		if name == "" || strings.Contains(name, "/") || slices.Contains(names, name) {
			continue
		}
		names = append(names, name)
	}
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = strconv.Quote(n)
	}
	return "lease_ignore_procs = [" + strings.Join(quoted, ", ") + "]"
}

// leaseCaller returns a function that sends op with *largs, as it is at
// the call, to the daemon and returns its lease reply, printing any
// error as agentbus lease sub.
func leaseCaller(ctx context.Context, sub string, largs *lease.Args, env []string, stderr io.Writer) func(op string) (*lease.Reply, bool) {
	return func(op string) (*lease.Reply, bool) {
		resp, code := callDaemon(ctx, env, daemon.Request{Op: op, Env: env, Lease: largs}, stderr)
		if code != 0 {
			return nil, false
		}
		if !resp.OK || resp.Lease == nil {
			fmt.Fprintf(stderr, "agentbus lease %s: %s\n", sub, resp.Error)
			return nil, false
		}
		return resp.Lease, true
	}
}
