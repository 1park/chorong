package main

import (
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/decide"
)

type verifySpec struct {
	raw       string
	itemID    string
	at        time.Time
	isCite    bool
	lastHuman bool
}

func parseVerifySpec(cmd, raw string, lastHuman bool) (verifySpec, error) {
	id, at, isCite, err := decide.ParseCite(raw)
	if err != nil {
		return verifySpec{}, err
	}
	if isCite && lastHuman {
		return verifySpec{}, fmt.Errorf("decide %s: cannot combine --last-human with <item>@<time>", cmd)
	}
	return verifySpec{
		raw:       raw,
		itemID:    id,
		at:        at,
		isCite:    isCite,
		lastHuman: lastHuman,
	}, nil
}

func (s verifySpec) verify(item *decide.Item) decide.VerifyResult {
	switch {
	case s.isCite:
		return decide.VerifyMessage(item, s.at)
	case s.lastHuman:
		return decide.VerifyLastHuman(item)
	default:
		return decide.VerifyAnswer(item)
	}
}

func (s verifySpec) label(itemID string) string {
	if s.isCite {
		return s.raw
	}
	return itemID
}

func cmdVerify(args []string, stdout, stderr io.Writer) int {
	args = hoistFlags(args, nil)
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonOut := fs.Bool("json", false, "print JSON")
	lastHuman := fs.Bool("last-human", false, "verify newest human UI message")
	if code, stop := stopped(parseFlags(fs, args)); stop {
		return code
	}
	raw, err := oneArg(fs.Args(), "id")
	if err != nil {
		return fail(stderr, err, 2)
	}
	spec, err := parseVerifySpec("verify", raw, *lastHuman)
	if err != nil {
		return fail(stderr, err, 2)
	}
	led, err := openLedger()
	if err != nil {
		return fail(stderr, err, 1)
	}
	item, err := led.Get(spec.itemID)
	if err != nil {
		return fail(stderr, err, 1)
	}
	res := spec.verify(&item)
	if *jsonOut {
		if wcode := writeJSON(stdout, stderr, res); wcode != 0 {
			return wcode
		}
		if !res.Verified {
			return 1
		}
		return 0
	}
	if !res.Verified {
		return fail(stderr, fmt.Errorf("%s: %s", spec.label(item.ID), res.Reason), 1)
	}
	fmt.Fprintf(stdout, "%s\t%s\n", res.Cite, oneLineVerifyText(res.Body()))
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
	lastHuman := fs.Bool("last-human", false, "forward newest human UI message")
	jsonOut := fs.Bool("json", false, "print JSON")
	if code, stop := stopped(parseFlags(fs, args)); stop {
		return code
	}
	raw, err := oneArg(fs.Args(), "id")
	if err != nil {
		return fail(stderr, err, 2)
	}
	spec, err := parseVerifySpec("forward", raw, *lastHuman)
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
	item, err := led.Get(spec.itemID)
	if err != nil {
		return fail(stderr, err, 1)
	}
	res := spec.verify(&item)
	if !res.Verified {
		if *jsonOut {
			if wcode := writeJSON(stdout, stderr, forwardOutput{VerifyResult: res, To: dest}); wcode != 0 {
				return wcode
			}
			return 1
		}
		return fail(stderr, fmt.Errorf("%s: %s", spec.label(item.ID), res.Reason), 1)
	}
	cfg, err := decide.LoadConfig()
	if err != nil {
		return fail(stderr, err, 1)
	}
	res, d, err := decide.ForwardVerified(&item, res, dest, cfg, agentbusRun, nil)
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
