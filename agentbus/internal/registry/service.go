package registry

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrSendOnlyService is returned when a send, reply, wake, or handoff targets
// a configured send-only service.
var ErrSendOnlyService = errors.New("send-only service")

// SendOnlyError names a send-only service that cannot receive messages or wakes.
type SendOnlyError struct {
	Name string
}

func (e *SendOnlyError) Error() string {
	return fmt.Sprintf("%s is a send-only service", e.Name)
}

// Is reports whether target is ErrSendOnlyService.
func (e *SendOnlyError) Is(target error) bool {
	return target == ErrSendOnlyService
}

// Service describes one daemon-configured send-only service caller.
type Service struct {
	Name  string
	Units []string
	When  string
}

// SetServices registers daemon-configured send-only service callers.
// machine is the <machine> component of service:<machine>/<unit> handles
// (defaults to "local"). probeUnit returns "alive", "gone", or "unreachable"
// for a systemd unit name.
func (r *Registry) SetServices(services []Service, machine string, probeUnit func(ctx context.Context, unit string) string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if machine == "" {
		machine = "local"
	}
	r.serviceMachine = machine
	r.probeUnit = probeUnit
	r.services = make(map[string]Service, len(services))
	r.serviceByUnit = make(map[string]string)
	for _, svc := range services {
		copied := Service{
			Name:  svc.Name,
			Units: slices.Clone(svc.Units),
			When:  svc.When,
		}
		r.services[svc.Name] = copied
		for _, unit := range copied.Units {
			r.serviceByUnit[unit] = svc.Name
		}
	}
}

// ServiceForUnit resolves a systemd user unit name to its configured bus name
// and service:<machine>/<unit> handle.
func (r *Registry) ServiceForUnit(unit string) (name, handle string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name, ok = r.serviceByUnit[unit]
	if !ok {
		return "", "", false
	}
	return name, r.serviceHandleLocked(unit), true
}

// ServiceWhen returns the configured when description for a service name, or "".
func (r *Registry) ServiceWhen(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.services[name].When
}

// ServiceTarget reports whether target is a configured service name or a
// service: handle, returning the display name for send-only error messages.
func (r *Registry) ServiceTarget(target string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.serviceTargetLocked(target)
}

// IsService reports whether target names a configured service or service handle.
func (r *Registry) IsService(target string) bool {
	_, ok := r.ServiceTarget(target)
	return ok
}

func (r *Registry) serviceTargetLocked(target string) (string, bool) {
	if _, ok := r.services[target]; ok {
		return target, true
	}
	rest, ok := strings.CutPrefix(target, "service:")
	if !ok {
		return "", false
	}
	machine, unit, found := strings.Cut(rest, "/")
	if found && (r.serviceMachine == "" || machine == r.serviceMachine) {
		if name, matched := r.serviceByUnit[unit]; matched {
			return name, true
		}
	}
	return target, true
}

func (r *Registry) serviceHandleLocked(unit string) string {
	machine := r.serviceMachine
	if machine == "" {
		machine = "local"
	}
	return "service:" + machine + "/" + unit
}

func (r *Registry) servicePrimaryHandleLocked(svc Service) string {
	if len(svc.Units) == 0 {
		return r.serviceHandleLocked("")
	}
	return r.serviceHandleLocked(svc.Units[0])
}

type serviceProbeTarget struct {
	handle string
	units  []string
}

func (r *Registry) serviceProbeTargetsLocked() ([]serviceProbeTarget, func(context.Context, string) string) {
	if len(r.services) == 0 {
		return nil, nil
	}
	targets := make([]serviceProbeTarget, 0, len(r.services))
	for _, svc := range r.services {
		targets = append(targets, serviceProbeTarget{
			handle: r.servicePrimaryHandleLocked(svc),
			units:  slices.Clone(svc.Units),
		})
	}
	return targets, r.probeUnit
}

func probeServiceUnits(ctx context.Context, probe func(context.Context, string) string, units []string) string {
	if probe == nil || len(units) == 0 {
		return "unreachable"
	}
	alive, gone, unreach := false, false, false
	for _, unit := range units {
		switch probe(ctx, unit) {
		case "alive":
			alive = true
		case "gone":
			gone = true
		default:
			unreach = true
		}
	}
	return pickLiveness(false, alive, gone, unreach)
}
