package tick

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/factory/internal/config"
	"github.com/chorong-sh/chorong/factory/internal/herdr"
	"github.com/chorong-sh/chorong/factory/internal/source"
	"github.com/chorong-sh/chorong/factory/internal/store"
	"github.com/chorong-sh/chorong/pkg/notify"
)

const notifySource = "factory"

const (
	eventStarted = "started"
	eventSettled = "settled"
	eventStuck   = "stuck"
	eventError   = "error"
)

type checkoutObservation struct {
	Checkout string
	Lane     string
	Blocked  bool
	Reasons  []string
}

type stuckAlert struct {
	Subject  string
	Title    string
	Body     string
	Metadata map[string]any
}

func (e *Engine) notifyEnabled() bool {
	if e == nil || e.Notifier == nil {
		return false
	}
	_, isNop := e.Notifier.(notify.Nop)
	return !isNop
}

func (e *Engine) notifyEvent(ctx context.Context, ev notify.Event) {
	if !e.notifyEnabled() {
		return
	}
	if ev.Version == 0 {
		ev.Version = notify.EventVersion
	}
	if ev.Source == "" {
		ev.Source = notifySource
	}
	if ev.Timestamp.IsZero() && e.Now != nil {
		ev.Timestamp = e.Now()
	}
	if err := e.Notifier.Notify(ctx, ev); err != nil {
		slog.Warn("notification delivery failed", "kind", ev.Kind, "subject", ev.Subject, "err", err)
	}
}

func (e *Engine) emitStarted(ctx context.Context, at time.Time, cand candidate, lane, line string) {
	if !e.notifyEnabled() {
		return
	}
	meta := map[string]any{
		"source":  cand.key,
		"item_id": cand.item.ID,
		"spawner": cand.cfg.Worker.Spawner,
	}
	if lane != "" {
		meta["lane"] = lane
	}
	body := cand.item.Title
	if cand.item.URL != "" {
		if body != "" {
			body += "\n"
		}
		body += cand.item.URL
	}
	e.notifyEvent(ctx, notify.Event{
		Kind:      eventStarted,
		Severity:  notify.SeverityInfo,
		Subject:   cand.item.ID,
		Title:     line,
		Body:      body,
		Timestamp: at,
		Metadata:  meta,
	})
}

func (e *Engine) emitSettled(ctx context.Context, at time.Time, target settleTarget, lane config.Lane) {
	if !e.notifyEnabled() {
		return
	}
	title := fmt.Sprintf("settled %s", target.it.ID)
	meta := map[string]any{
		"source":  target.it.Source,
		"item_id": target.it.ID,
	}
	if lane.Name != "" {
		title += " (lane " + lane.Name + ")"
		meta["lane"] = lane.Name
	}
	body := target.it.Title
	if target.it.URL != "" {
		if body != "" {
			body += "\n"
		}
		body += target.it.URL
	}
	e.notifyEvent(ctx, notify.Event{
		Kind:      eventSettled,
		Severity:  notify.SeverityInfo,
		Subject:   target.it.ID,
		Title:     title,
		Body:      body,
		Timestamp: at,
		Metadata:  meta,
	})
}

func (e *Engine) emitError(ctx context.Context, at time.Time, stage, subject string, err error) {
	if err == nil || !e.notifyEnabled() {
		return
	}
	meta := map[string]any{
		"stage": stage,
	}
	if subject != "" {
		meta["subject"] = subject
	}
	e.notifyEvent(ctx, notify.Event{
		Kind:      eventError,
		Severity:  notify.SeverityError,
		Subject:   subject,
		Title:     fmt.Sprintf("factory %s failed", stage),
		Body:      err.Error(),
		Timestamp: at,
		Metadata:  meta,
	})
}

func (e *Engine) checkStuck(ctx context.Context, at time.Time, localTabs []herdr.Tab, localWorkspaces []herdr.Workspace, snaps machineSnaps, checkouts []checkoutObservation) {
	if !e.notifyEnabled() {
		return
	}
	if snaps == nil {
		snaps = machineSnaps{}
	}
	snaps[""] = tabSnap{tabs: localTabs, workspaces: localWorkspaces}

	var active []store.NotifyEpisodeInput
	alerts := make(map[string]stuckAlert)
	scopes := e.collectClaimStuck(ctx, snaps, &active, alerts)

	seenCheckouts := make(map[string]struct{}, len(checkouts))
	for _, obs := range checkouts {
		if obs.Checkout == "" {
			continue
		}
		if _, dup := seenCheckouts[obs.Checkout]; dup {
			continue
		}
		seenCheckouts[obs.Checkout] = struct{}{}
		key := "stuck:checkout:" + obs.Checkout
		scopes = append(scopes, key)
		if !obs.Blocked || len(obs.Reasons) == 0 {
			continue
		}
		detail := strings.Join(obs.Reasons, "; ")
		active = append(active, store.NotifyEpisodeInput{
			Key:    key,
			Kind:   eventStuck,
			After:  e.Config.Defaults.StuckAfter,
			Detail: detail,
		})
		title := fmt.Sprintf("checkout %s blocked with no working agent", obs.Checkout)
		if obs.Lane != "" {
			title = fmt.Sprintf("lane %s checkout %s blocked with no working agent", obs.Lane, obs.Checkout)
		}
		meta := map[string]any{
			"checkout": obs.Checkout,
			"reasons":  obs.Reasons,
		}
		if obs.Lane != "" {
			meta["lane"] = obs.Lane
		}
		alerts[key] = stuckAlert{
			Subject:  obs.Checkout,
			Title:    title,
			Body:     detail,
			Metadata: meta,
		}
	}

	episodes, err := e.Store.ReconcileNotifyEpisodes(ctx, active, scopes, at, e.Config.Defaults.NotifyCooldown)
	if err != nil {
		slog.Warn("reconcile stuck notification episodes failed", "err", err)
		return
	}
	for _, ep := range episodes {
		alert, ok := alerts[ep.Key]
		if !ok {
			continue
		}
		e.notifyEvent(ctx, notify.Event{
			Kind:      eventStuck,
			Severity:  notify.SeverityWarn,
			Subject:   alert.Subject,
			Title:     alert.Title,
			Body:      alert.Body,
			Timestamp: at,
			Metadata:  alert.Metadata,
		})
	}
}

func (e *Engine) collectClaimStuck(ctx context.Context, snaps machineSnaps, active *[]store.NotifyEpisodeInput, alerts map[string]stuckAlert) []string {
	claims, err := e.Store.ActiveClaims(ctx)
	if err != nil {
		slog.Warn("load active claims for stuck check failed", "err", err)
		return nil
	}
	unreachableSources := make(map[string]bool)
	for _, claim := range claims {
		if e.Only != "" && claim.Source != e.Only {
			continue
		}
		if claim.State != store.Started || claim.Spawner == config.SpawnerSubagent {
			continue
		}
		cfg, err := e.configFor(claim.Source)
		if errors.Is(err, config.ErrSourceNotFound) {
			continue
		}
		if err != nil {
			slog.Warn("resolve source config for stuck check failed", "source", claim.Source, "id", claim.ID, "err", err)
			unreachableSources[claim.Source] = true
			continue
		}
		lane, err := e.claimLane(claim.Lane)
		if err != nil {
			slog.Warn("resolve lane for stuck check failed", "source", claim.Source, "id", claim.ID, "lane", claim.Lane, "err", err)
			unreachableSources[claim.Source] = true
			continue
		}
		snap, ok := snaps[lane.Machine]
		if !ok {
			m, merr := e.machineFor(lane)
			if merr != nil {
				slog.Warn("resolve lane machine for stuck check failed", "lane", lane.Name, "err", merr)
				unreachableSources[claim.Source] = true
				continue
			}
			snap, merr = e.tabSnap(ctx, m.Sessions)
			if herdr.Unreachable(merr) {
				unreachableSources[claim.Source] = true
				continue
			}
			if merr != nil {
				slog.Warn("read lane tabs for stuck check failed", "lane", lane.Name, "err", merr)
				unreachableSources[claim.Source] = true
				continue
			}
			snaps[lane.Machine] = snap
		}
		it, err := e.Store.Item(ctx, claim.Source, claim.ID)
		if errors.Is(err, source.ErrNotFound) {
			it = source.Item{Source: claim.Source, ID: claim.ID}
		} else if err != nil {
			slog.Warn("load item for stuck check failed", "source", claim.Source, "id", claim.ID, "err", err)
			unreachableSources[claim.Source] = true
			continue
		}
		tab, found, err := snap.find(it, cfg, claim.TabID)
		if err != nil {
			slog.Warn("match tab for stuck check failed", "source", claim.Source, "id", claim.ID, "err", err)
			continue
		}
		reason := ""
		switch {
		case !found:
			reason = "worker tab missing"
		case tab.AgentStatus == herdr.AgentStatusDone:
			reason = "worker tab exited (done)"
		case tab.AgentStatus == herdr.AgentStatusIdle:
			reason = "worker tab idle"
		default:
			continue
		}

		key := "stuck:claim:" + claim.Source + ":" + claim.ID
		detail := fmt.Sprintf("%s (%s): %s without landing; inspect tab or run `factory release %s`", claim.ID, claim.Source, reason, claim.ID)
		*active = append(*active, store.NotifyEpisodeInput{
			Key:    key,
			Kind:   eventStuck,
			After:  0,
			Detail: detail,
		})
		meta := map[string]any{
			"source":  claim.Source,
			"item_id": claim.ID,
			"reason":  reason,
		}
		if claim.TabID != "" {
			meta["tab_id"] = claim.TabID
		}
		if lane.Name != "" {
			meta["lane"] = lane.Name
		}
		alerts[key] = stuckAlert{
			Subject:  claim.ID,
			Title:    fmt.Sprintf("%s %s without landing", claim.ID, reason),
			Body:     detail,
			Metadata: meta,
		}
	}

	var scopes []string
	for i := range e.Config.Sources {
		srcKey := e.Config.Sources[i].Kind + ":" + e.Config.Sources[i].Name
		if e.Only != "" && srcKey != e.Only {
			continue
		}
		if unreachableSources[srcKey] {
			continue
		}
		scopes = append(scopes, "stuck:claim:"+srcKey+":*")
	}
	return scopes
}
