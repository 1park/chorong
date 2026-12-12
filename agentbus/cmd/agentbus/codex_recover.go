package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter/herdr"
	"github.com/chorong-sh/chorong/agentbus/internal/codexrecover"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
)

func cmdCodexRecover(ctx context.Context, args, env []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("codex-recover", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var req codexrecover.Request
	var handle string
	fs.StringVar(&req.Socket, "socket", "", "absolute private App Server socket")
	fs.StringVar(&handle, "handle", "", "exact local Herdr session handle")
	fs.StringVar(&req.Account, "account", "", "expected App Server account ID")
	fs.StringVar(&req.Bucket, "bucket", "", "exact quota bucket ID")
	fs.StringVar(&req.Thread, "thread", "", "exact Codex thread ID")
	fs.StringVar(&req.FailedTurn, "turn", "", "known failed Codex turn ID")
	fs.BoolVar(&req.Watch, "watch", false, "watch for new failures and report readiness for manual resume")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || req.Socket == "" || handle == "" || req.Account == "" ||
		req.Bucket == "" || req.Thread == "" || req.Watch == (req.FailedTurn != "") {
		fmt.Fprintln(stderr, "agentbus codex-recover: socket, handle, account, bucket, thread and either --watch or --turn are required")
		return 2
	}
	state, err := paths.StateDir(env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus codex-recover: %v\n", err)
		return 1
	}
	req.StateDir = filepath.Join(state, "codex-recovery")
	ad := &herdr.Adapter{Env: env, HoldScrolledPanes: true}
	req.Check = func(ctx context.Context, readiness bool) error {
		err := ad.CheckManagedCodex(ctx, handle, req.Thread, req.Socket, readiness)
		if errors.Is(err, herdr.ErrManagedCodexBinding) {
			return errors.Join(codexrecover.ErrBindingChanged, err)
		}
		return err
	}
	req.Report = func(status string) { fmt.Fprintln(stdout, status) }
	if err := codexrecover.Run(ctx, req); err != nil {
		fmt.Fprintf(stderr, "agentbus codex-recover: %v\n", err)
		return 1
	}
	return 0
}
