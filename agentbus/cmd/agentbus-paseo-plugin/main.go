// Command agentbus-paseo-plugin implements the agentbus v1 JSON-over-stdio
// transport plugin protocol backed by the Paseo CLI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/chorong-sh/chorong/pkg/version"
)

const usage = `Usage: agentbus-paseo-plugin [flags]

agentbus-paseo-plugin implements the agentbus v1 JSON-over-stdio transport
plugin protocol for Paseo agents. It reads one JSON request from stdin and
writes one JSON response to stdout.

Flags:
  --paseo <path>            Path to paseo binary (default: PASEO_CLI, else paseo on PATH)
  --home <path>             Pass --home <path> to paseo for the local daemon
  --host <label>=<endpoint> Remote Paseo daemon (repeatable; addressed as paseo:<label>/<id>)
  --timeout <duration>      Per-CLI call timeout (default: 5s)
  --version                 Print version and exit
  -h, --help                Print this help
`

const maxRequestBytes = 4 << 20

type hostListFlag struct {
	order []string
	hosts map[string]string
}

func (f *hostListFlag) String() string {
	if len(f.order) == 0 {
		return ""
	}
	parts := make([]string, 0, len(f.order))
	for _, label := range f.order {
		parts = append(parts, label+"="+f.hosts[label])
	}
	return strings.Join(parts, ",")
}

func (f *hostListFlag) Set(val string) error {
	label, endpoint, ok := strings.Cut(val, "=")
	if !ok {
		return fmt.Errorf("invalid --host %q: expected <label>=<endpoint>", val)
	}
	label = strings.TrimSpace(label)
	endpoint = strings.TrimSpace(endpoint)
	if label == "" || endpoint == "" {
		return fmt.Errorf("invalid --host %q: label and endpoint must be non-empty", val)
	}
	if label == localMachine {
		return fmt.Errorf("invalid --host %q: label %q is reserved for the local daemon", val, localMachine)
	}
	if strings.ContainsAny(label, "/: \t\r\n") {
		return fmt.Errorf("invalid --host %q: label contains invalid characters", val)
	}
	if f.hosts == nil {
		f.hosts = map[string]string{}
	}
	if _, dup := f.hosts[label]; dup {
		return fmt.Errorf("duplicate --host label %q", label)
	}
	f.hosts[label] = endpoint
	f.order = append(f.order, label)
	return nil
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Environ(), os.Stdin, os.Stdout, os.Stderr, defaultDeps()))
}

func run(ctx context.Context, args, env []string, stdin io.Reader, stdout, stderr io.Writer, d deps) int {
	if ctx == nil {
		ctx = context.Background()
	}
	d = d.withDefaults()

	fs := flag.NewFlagSet("agentbus-paseo-plugin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	var paseoFlag string
	var homeFlag string
	var hosts hostListFlag
	timeout := defaultTimeout
	var showVersion bool

	fs.StringVar(&paseoFlag, "paseo", "", "Path to paseo CLI binary")
	fs.StringVar(&homeFlag, "home", "", "Local Paseo daemon home")
	fs.Var(&hosts, "host", "Remote Paseo daemon (<label>=<endpoint>, repeatable)")
	fs.DurationVar(&timeout, "timeout", defaultTimeout, "Per-CLI call timeout")
	fs.BoolVar(&showVersion, "version", false, "Print version and exit")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintln(stderr, "run 'agentbus-paseo-plugin --help' for usage")
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "agentbus-paseo-plugin: unexpected argument %q\nrun 'agentbus-paseo-plugin --help' for usage\n", fs.Arg(0))
		return 2
	}
	if timeout <= 0 {
		fmt.Fprintf(stderr, "agentbus-paseo-plugin: --timeout must be positive (got %s)\n", timeout)
		return 2
	}
	if showVersion {
		fmt.Fprintln(stdout, version.Format("agentbus-paseo-plugin"))
		return 0
	}

	rawReq, err := io.ReadAll(io.LimitReader(stdin, maxRequestBytes+1))
	if err != nil {
		fmt.Fprintf(stderr, "agentbus-paseo-plugin: read stdin: %v\n", err)
		return 1
	}
	if len(rawReq) > maxRequestBytes {
		fmt.Fprintf(stderr, "agentbus-paseo-plugin: request exceeded %d bytes\n", maxRequestBytes)
		return 1
	}

	var req request
	if err := json.Unmarshal(rawReq, &req); err != nil {
		fmt.Fprintf(stderr, "agentbus-paseo-plugin: decode request: %v\n", err)
		return 1
	}
	if req.Version != protocolVersion {
		fmt.Fprintf(stderr, "agentbus-paseo-plugin: unsupported protocol version %d\n", req.Version)
		return 1
	}

	paseoCandidate := strings.TrimSpace(paseoFlag)
	if paseoCandidate == "" {
		paseoCandidate = strings.TrimSpace(envValue(env, "PASEO_CLI"))
	}
	if paseoCandidate == "" {
		paseoCandidate = "paseo"
	}

	h := &handler{
		paseoCandidate: paseoCandidate,
		home:           strings.TrimSpace(homeFlag),
		hostOrder:      hosts.order,
		hosts:          hosts.hosts,
		timeout:        timeout,
		deps:           d,
	}

	resp, err := h.handle(ctx, req)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus-paseo-plugin: %v\n", err)
		return 1
	}

	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(resp); err != nil {
		fmt.Fprintf(stderr, "agentbus-paseo-plugin: encode response: %v\n", err)
		return 1
	}
	return 0
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for _, entry := range env {
		if val, ok := strings.CutPrefix(entry, prefix); ok {
			return val
		}
	}
	return ""
}
