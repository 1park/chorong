package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	pkgservice "github.com/chorong-sh/chorong/pkg/service"
	executor "github.com/jaeyeom/go-cmdexec"
)

func TestPrsyncServiceConformance(t *testing.T) {
	cfgPath := writeScanConfig(t, "state_file="+filepath.Join(t.TempDir(), "state.json")+"\n")
	pkgservice.RunCLIConformance(t, pkgservice.ConformanceConfig{
		SupportsDaemon:   true,
		SupportsSchedule: true,
		ExtraInstallArgs: []string{"--config", cfgPath},
		Run: func(sys *pkgservice.System, args []string) (string, string, int) {
			prevSys := testServiceSystem
			prevExe := testServiceExecutable
			prevLook := testServiceLookPath
			prevEnv := testServiceEnviron
			testServiceSystem = sys
			testServiceExecutable = func() (string, error) { return "/opt/chorong/bin/prsync", nil }
			testServiceLookPath = func(file string) (string, error) { return "/usr/local/bin/" + file, nil }
			testServiceEnviron = func() []string { return []string{"HOME=/home/tester", "PATH=/usr/bin:/bin"} }
			defer func() {
				testServiceSystem = prevSys
				testServiceExecutable = prevExe
				testServiceLookPath = prevLook
				testServiceEnviron = prevEnv
			}()
			var stdout, stderr bytes.Buffer
			code := Execute(context.Background(), append([]string{"service"}, args...), &stdout, &stderr, executor.NewBasicExecutor())
			return stdout.String(), stderr.String(), code
		},
	})
}

func TestPrsyncServiceRenderDaemonAndSchedule(t *testing.T) {
	cfgPath := writeScanConfig(t, "state_file="+filepath.Join(t.TempDir(), "state.json")+"\n")

	runWith := func(sys *pkgservice.System, args ...string) (string, string, int) {
		prevSys := testServiceSystem
		prevExe := testServiceExecutable
		prevLook := testServiceLookPath
		prevEnv := testServiceEnviron
		testServiceSystem = sys
		testServiceExecutable = func() (string, error) { return "/opt/chorong/bin/prsync", nil }
		testServiceLookPath = func(file string) (string, error) { return "/usr/local/bin/" + file, nil }
		testServiceEnviron = func() []string { return []string{"HOME=/home/tester", "PATH=/usr/bin:/bin"} }
		defer func() {
			testServiceSystem = prevSys
			testServiceExecutable = prevExe
			testServiceLookPath = prevLook
			testServiceEnviron = prevEnv
		}()
		var stdout, stderr bytes.Buffer
		code := Execute(context.Background(), append([]string{"service"}, args...), &stdout, &stderr, executor.NewBasicExecutor())
		return stdout.String(), stderr.String(), code
	}

	t.Run("daemon runs prsync loop", func(t *testing.T) {
		pkgservice.RunCLIConformance(t, pkgservice.ConformanceConfig{
			SupportsDaemon:   true,
			SupportsSchedule: true,
			ExtraInstallArgs: []string{"--config", cfgPath},
			Run: func(sys *pkgservice.System, args []string) (string, string, int) {
				return runWith(sys, args...)
			},
		})
	})

	t.Run("schedule mode uses --max-rounds 1", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		prevExe := testServiceExecutable
		prevLook := testServiceLookPath
		prevEnv := testServiceEnviron
		testServiceExecutable = func() (string, error) { return "/opt/chorong/bin/prsync", nil }
		testServiceLookPath = func(file string) (string, error) { return "/usr/local/bin/" + file, nil }
		testServiceEnviron = func() []string { return []string{"HOME=/home/tester", "PATH=/usr/bin:/bin"} }
		defer func() {
			testServiceExecutable = prevExe
			testServiceLookPath = prevLook
			testServiceEnviron = prevEnv
		}()
		code := Execute(context.Background(), []string{
			"service", "install", "--backend", "cron", "--mode", "schedule", "--cron", "*/10 * * * *", "--config", cfgPath, "--dry-run",
		}, &stdout, &stderr, executor.NewBasicExecutor())
		if code != 0 || stderr.String() != "" {
			t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
		}
		for _, want := range []string{
			"# crontab:prsync",
			"*/10 * * * *",
			"/opt/chorong/bin/prsync loop --max-rounds 1 --config",
		} {
			if !strings.Contains(stdout.String(), want) {
				t.Fatalf("missing %q in:\n%s", want, stdout.String())
			}
		}
	})
}
