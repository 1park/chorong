package notify

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// CheckStatus reports the preflight readiness of a configured sink.
type CheckStatus string

const (
	// CheckOK indicates the sink configuration and target dependency look ready.
	CheckOK CheckStatus = "ok"
	// CheckFail indicates a misconfiguration or missing dependency.
	CheckFail CheckStatus = "fail"
)

// CheckResult describes the preflight check outcome for one SinkConfig.
type CheckResult struct {
	Index  int         `json:"index"`
	Kind   string      `json:"kind"`
	Status CheckStatus `json:"status"`
	Detail string      `json:"detail"`
	Hint   string      `json:"hint,omitempty"`
	Err    error       `json:"-"`
}

// Check validates every SinkConfig in cfgs and inspects runtime prerequisites
// (external binaries on PATH or file output paths) without sending events.
func Check(_ context.Context, cfgs []SinkConfig, opts BuildOptions) []CheckResult {
	resolved := opts.resolved()
	results := make([]CheckResult, len(cfgs))
	for i, cfg := range cfgs {
		res := cfg.checkWith(resolved)
		res.Index = i
		results[i] = res
	}
	return results
}

// Check validates c and checks its runtime prerequisites without sending events.
func (c SinkConfig) Check(_ context.Context, opts BuildOptions) CheckResult {
	return c.checkWith(opts.resolved())
}

// CheckError returns a joined error across any failed CheckResults, or nil if
// every check succeeded.
func CheckError(results []CheckResult) error {
	var errs []error
	for _, r := range results {
		if r.Status != CheckFail {
			continue
		}
		if r.Err != nil {
			errs = append(errs, fmt.Errorf("sink[%d] (%s): %w", r.Index, r.Kind, r.Err))
		} else {
			errs = append(errs, fmt.Errorf("sink[%d] (%s): %s", r.Index, r.Kind, r.Detail))
		}
	}
	return errors.Join(errs...)
}

func (c SinkConfig) checkWith(opts BuildOptions) CheckResult {
	if err := c.Validate(); err != nil {
		return CheckResult{
			Kind:   c.Kind,
			Status: CheckFail,
			Detail: err.Error(),
			Err:    err,
		}
	}

	switch c.Kind {
	case KindNone:
		return CheckResult{
			Kind:   c.Kind,
			Status: CheckOK,
			Detail: "disabled (none)",
		}
	case KindAgentbus:
		bin := c.Bin
		if bin == "" {
			bin = defaultAgentbusBin
		}
		path, err := opts.Runner.LookPath(bin)
		if err != nil {
			return CheckResult{
				Kind:   c.Kind,
				Status: CheckFail,
				Detail: fmt.Sprintf("%q not found: %v", bin, err),
				Hint:   "install agentbus on PATH or set bin on the notify sink",
				Err:    err,
			}
		}
		return CheckResult{
			Kind:   c.Kind,
			Status: CheckOK,
			Detail: fmt.Sprintf("to %s via %s", c.To, path),
		}
	case KindDecide:
		bin := c.Bin
		if bin == "" {
			bin = defaultDecideBin
		}
		path, err := opts.Runner.LookPath(bin)
		if err != nil {
			return CheckResult{
				Kind:   c.Kind,
				Status: CheckFail,
				Detail: fmt.Sprintf("%q not found: %v", bin, err),
				Hint:   "install decide on PATH or set bin on the notify sink",
				Err:    err,
			}
		}
		return CheckResult{
			Kind:   c.Kind,
			Status: CheckOK,
			Detail: path,
		}
	case KindCommand:
		path, err := opts.Runner.LookPath(c.Argv[0])
		if err != nil {
			return CheckResult{
				Kind:   c.Kind,
				Status: CheckFail,
				Detail: fmt.Sprintf("%q not found: %v", c.Argv[0], err),
				Hint:   fmt.Sprintf("ensure %q is executable or on PATH", c.Argv[0]),
				Err:    err,
			}
		}
		return CheckResult{
			Kind:   c.Kind,
			Status: CheckOK,
			Detail: path,
		}
	case KindStderr:
		return CheckResult{
			Kind:   c.Kind,
			Status: CheckOK,
			Detail: fmt.Sprintf("stderr (%s)", c.effectiveFormat()),
		}
	case KindFile:
		if err := checkFileTarget(c.Path); err != nil {
			return CheckResult{
				Kind:   c.Kind,
				Status: CheckFail,
				Detail: err.Error(),
				Hint:   "choose a writable file path whose parent directory is not a regular file",
				Err:    err,
			}
		}
		return CheckResult{
			Kind:   c.Kind,
			Status: CheckOK,
			Detail: fmt.Sprintf("%s (%s)", c.Path, c.effectiveFormat()),
		}
	default:
		err := fmt.Errorf("unknown sink kind %q", c.Kind)
		return CheckResult{
			Kind:   c.Kind,
			Status: CheckFail,
			Detail: err.Error(),
			Err:    err,
		}
	}
}

func checkFileTarget(path string) error {
	info, err := os.Stat(path)
	if err == nil {
		if info.IsDir() {
			return fmt.Errorf("path %q is a directory", path)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("stat %q: %w", path, err)
	}
	dir := filepath.Dir(path)
	dirInfo, err := os.Stat(dir)
	if err == nil && !dirInfo.IsDir() {
		return fmt.Errorf("parent %q is not a directory", dir)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("stat parent %q: %w", dir, err)
	}
	return nil
}
