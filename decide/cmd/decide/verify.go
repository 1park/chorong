package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/chorong-sh/chorong/decide"
)

func cmdVerify(args []string, stdout, stderr io.Writer) int {
	args = hoistFlags(args, nil)
	fs, jsonOut, code := itemCmd("verify", args, stderr)
	if fs == nil {
		return code
	}
	id, err := oneArg(fs.Args(), "id")
	if err != nil {
		return fail(stderr, err, 2)
	}
	led, err := openLedger()
	if err != nil {
		return fail(stderr, err, 1)
	}
	item, err := led.Get(id)
	if err != nil {
		return fail(stderr, err, 1)
	}
	res := decide.VerifyAnswer(&item)
	if jsonOut {
		if wcode := writeJSON(stdout, stderr, res); wcode != 0 {
			return wcode
		}
		if !res.Verified {
			return 1
		}
		return 0
	}
	if !res.Verified {
		return fail(stderr, fmt.Errorf("%s: %s", item.ID, res.Reason), 1)
	}
	fmt.Fprintf(stdout, "%s\t%s\n", res.Cite, oneLineVerifyText(res.Answer))
	return 0
}

type forwardOutput struct {
	decide.VerifyResult
	To       string           `json:"to"`
	Target   string           `json:"target,omitempty"`
	Delivery *decide.Delivery `json:"delivery,omitempty"`
}

func cmdForward(args []string, stdout, stderr io.Writer) int {
	args = hoistFlags(args, map[string]bool{"to": true})
	fs := flag.NewFlagSet("forward", flag.ContinueOnError)
	fs.SetOutput(stderr)
	to := fs.String("to", "", "recipient agent name or target")
	jsonOut := fs.Bool("json", false, "print JSON")
	if code, stop := stopped(parseFlags(fs, args)); stop {
		return code
	}
	id, err := oneArg(fs.Args(), "id")
	if err != nil {
		return fail(stderr, err, 2)
	}
	dest := strings.TrimSpace(*to)
	if dest == "" {
		return fail(stderr, fmt.Errorf("decide forward requires --to <agent>"), 2)
	}
	led, err := openLedger()
	if err != nil {
		return fail(stderr, err, 1)
	}
	item, err := led.Get(id)
	if err != nil {
		return fail(stderr, err, 1)
	}
	res := decide.VerifyAnswer(&item)
	if !res.Verified {
		if *jsonOut {
			if wcode := writeJSON(stdout, stderr, forwardOutput{VerifyResult: res, To: dest}); wcode != 0 {
				return wcode
			}
			return 1
		}
		return fail(stderr, fmt.Errorf("%s: %s", item.ID, res.Reason), 1)
	}
	cfg, err := decide.LoadConfig()
	if err != nil {
		return fail(stderr, err, 1)
	}
	res, d, err := decide.ForwardAnswer(&item, dest, cfg, agentbusRun, nil)
	if err != nil {
		return fail(stderr, err, 1)
	}
	if *jsonOut {
		return writeJSON(stdout, stderr, forwardOutput{
			VerifyResult: res,
			To:           dest,
			Target:       d.Target,
			Delivery:     &d,
		})
	}
	fmt.Fprintf(stdout, "forwarded %s to %s\n", res.Cite, dest)
	return 0
}

func oneLineVerifyText(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}
