package cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/chorong-sh/chorong/pkg/toolcli"
	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/dispatch"
	"github.com/chorong-sh/chorong/prsync/internal/herdr"
	"github.com/chorong-sh/chorong/prsync/internal/loop"
	executor "github.com/jaeyeom/go-cmdexec"
	"github.com/spf13/cobra"
)

func newPrsyncTool() toolcli.Tool {
	return newPrsyncToolWithConfig("")
}

func newPrsyncToolWithConfig(configPath string) toolcli.Tool {
	return toolcli.Tool{
		Name:             "prsync",
		MainPackage:      "github.com/chorong-sh/chorong/prsync/cmd/prsync",
		SkillText:        skillText,
		RequiredCommands: []string{"gh", "git", "herdr"},
		ExtraDoctorCheckGroups: []toolcli.DoctorCheckGroup{
			func(ctx context.Context, _ bool) []toolcli.CheckResult { return doctorPrsyncChecks(ctx, configPath) },
		},
	}
}

func doctorPrsyncChecks(ctx context.Context, configPath string) []toolcli.CheckResult {
	cfg, err := config.Load(configPath)
	if err != nil {
		return []toolcli.CheckResult{
			{
				Name:   "dispatch-threads",
				Status: toolcli.StatusFail,
				Detail: fmt.Sprintf("unknown (config error: %v)", err),
				Hint:   "fix the configuration file syntax or values",
			},
			{
				Name:   "loop",
				Status: toolcli.StatusWarn,
				Detail: fmt.Sprintf("unknown (config error: %v)", err),
			},
		}
	}
	rep := loop.Inspect(filepath.Dir(cfg.StateFile), cfg.SourcePath, configPath != "", time.Now(), loop.DefaultStaleAfter, loop.ProcessAlive)
	checks := []toolcli.CheckResult{
		{
			Name:   "dispatch-threads",
			Status: toolcli.StatusOK,
			Detail: fmt.Sprintf("dispatch_threads=%s", cfg.DispatchThreads),
		},
		doctorLoopCheckResult(rep),
	}
	if chk, ok := doctorBlockedLeaseHolderCheck(ctx, cfg, rep); ok {
		checks = append(checks, chk)
	}
	return checks
}

func doctorBlockedLeaseHolderCheck(ctx context.Context, cfg config.Config, rep loop.StatusReport) (toolcli.CheckResult, bool) {
	var blocked *dispatch.BlockedLeaseHolder
	var checked bool
	if cfg.GateLease != "off" && cfg.LeaseBlockedHolderAfter > 0 {
		exec := executor.NewBasicExecutor()
		h := herdr.NewClient(exec, cfg.HerdrBin)
		p := gateProbes(exec, h)
		p.Remote = func(machine string) dispatch.RemoteHerdr { return machineHerdr(exec, cfg, machine) }
		blocked, checked, _ = dispatch.CheckBlockedLeaseHolder(ctx, h, cfg, p, time.Now())
	}
	if !checked && rep.State == loop.StateRunning && rep.BlockedLeaseHolder != nil {
		blocked = rep.BlockedLeaseHolder
	}
	if blocked == nil {
		return toolcli.CheckResult{}, false
	}
	who := blocked.Name
	if who == "" {
		who = blocked.Handle
	}
	pane := blocked.PaneID
	if blocked.Machine != "" && pane != "" {
		pane = blocked.PaneID + "@" + blocked.Machine
	}
	if pane != "" && pane != who {
		who = fmt.Sprintf("%s (pane %s)", who, pane)
	}
	return toolcli.CheckResult{
		Name:   "lease-holder",
		Status: toolcli.StatusWarn,
		Detail: fmt.Sprintf("lease holder %s on %s has been blocked for %s (since %s; not taking over)", who, blocked.Checkout, blocked.BlockedFor, blocked.BlockedSince.Format(time.RFC3339)),
		Hint:   "answer or release the blocked agent manually; prsync never takes over the lease",
	}, true
}

func doctorLoopCheckResult(rep loop.StatusReport) toolcli.CheckResult {
	switch rep.State {
	case loop.StateStale:
		return toolcli.CheckResult{
			Name:   "loop",
			Status: toolcli.StatusWarn,
			Detail: rep.Detail,
			Hint:   "run `prsync loop --ensure` to restart the loop",
		}
	default:
		return toolcli.CheckResult{
			Name:   "loop",
			Status: toolcli.StatusOK,
			Detail: rep.Detail,
		}
	}
}

func runToolCLI(cmd *cobra.Command, name string, args []string, stdout, stderr io.Writer) error {
	forwarded := []string{name}
	for _, boolFlag := range []string{"json", "check", "offline", "dry-run", "force"} {
		if cmd.Flags().Changed(boolFlag) {
			v, _ := cmd.Flags().GetBool(boolFlag)
			if v {
				forwarded = append(forwarded, "--"+boolFlag)
			} else {
				forwarded = append(forwarded, "--"+boolFlag+"=false")
			}
		}
	}
	for _, strFlag := range []string{"ref", "scope", "dir"} {
		if cmd.Flags().Changed(strFlag) {
			v, _ := cmd.Flags().GetString(strFlag)
			forwarded = append(forwarded, "--"+strFlag, v)
		}
	}
	if cmd.Flags().Changed("agent") {
		agents, _ := cmd.Flags().GetStringSlice("agent")
		for _, a := range agents {
			forwarded = append(forwarded, "--agent", a)
		}
	}
	var configPath string
	if cmd.Flags().Changed("config") {
		configPath, _ = cmd.Flags().GetString("config")
	}
	forwarded = append(forwarded, args...)
	code, _ := newPrsyncToolWithConfig(configPath).Handle(cmd.Context(), forwarded, stdout, stderr)
	if code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}

func addToolCLICommands(root *cobra.Command, stdout, stderr io.Writer) {
	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Print build version and VCS revision",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runToolCLI(cmd, "version", args, stdout, stderr)
		},
	}
	versionCmd.Flags().Bool("json", false, "emit JSON output")

	updateCmd := &cobra.Command{
		Use:   "update",
		Short: "Check for or install the latest prsync binary",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runToolCLI(cmd, "update", args, stdout, stderr)
		},
	}
	updateCmd.Flags().Bool("check", false, "check only without installing")
	updateCmd.Flags().String("ref", "latest", "target branch, tag, or module version")
	updateCmd.Flags().Bool("json", false, "emit JSON output")

	doctorCmd := &cobra.Command{
		Use:   "doctor",
		Short: "Run standard diagnostics",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runToolCLI(cmd, "doctor", args, stdout, stderr)
		},
	}
	doctorCmd.Flags().String("config", "", "config file path")
	doctorCmd.Flags().Bool("json", false, "emit JSON output")
	doctorCmd.Flags().Bool("offline", false, "skip network-dependent checks")

	skillCmd := &cobra.Command{
		Use:   "skill",
		Short: "Print or install the embedded prsync skill",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runToolCLI(cmd, "skill", args, stdout, stderr)
		},
	}
	skillCmd.Flags().StringSlice("agent", nil, "target agent")
	skillCmd.Flags().String("scope", "user", "install scope (user or project)")
	skillCmd.Flags().String("dir", "", "override target directory")
	skillCmd.Flags().Bool("dry-run", false, "report without modifying disk")
	skillCmd.Flags().Bool("force", false, "overwrite foreign skill files")
	skillCmd.Flags().Bool("json", false, "emit JSON output")

	root.AddCommand(versionCmd, updateCmd, doctorCmd, skillCmd)
}
