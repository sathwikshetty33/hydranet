package deception

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

var (
	ErrInvalidDestination   = errors.New("invalid destination metadata")
	ErrUnknownDestination   = errors.New("unknown destination")
	ErrAmbiguousDestination = errors.New("ambiguous destination")
	ErrUnsupportedProtocol  = errors.New("unsupported protocol")
)

// ServiceProfileRegistry stores immutable profile snapshots for destination
// resolution. Registration rejects duplicate names and invalid destinations.
type ServiceProfileRegistry struct {
	mu       sync.RWMutex
	profiles []protocolhandler.ServiceProfile
	names    map[string]struct{}
}

func NewServiceProfileRegistry(profiles []protocolhandler.ServiceProfile) (*ServiceProfileRegistry, error) {
	r := &ServiceProfileRegistry{names: make(map[string]struct{})}
	for _, profile := range profiles {
		if err := r.Register(profile); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func (r *ServiceProfileRegistry) Register(profile protocolhandler.ServiceProfile) error {
	profile.Name = strings.TrimSpace(profile.Name)
	profile.Protocol = strings.ToLower(strings.TrimSpace(profile.Protocol))
	if profile.Name == "" || profile.Protocol == "" || len(profile.Destinations) == 0 {
		return errors.New("service profile requires name, protocol, and at least one destination")
	}
	if profile.HTTP.StatusCode != 0 && (profile.HTTP.StatusCode < 100 || profile.HTTP.StatusCode > 599) {
		return fmt.Errorf("profile %q has invalid HTTP status code %d", profile.Name, profile.HTTP.StatusCode)
	}
	for i := range profile.Destinations {
		d := &profile.Destinations[i]
		if d.IP == nil || d.IP.To16() == nil || d.Port == 0 {
			return fmt.Errorf("profile %q has invalid destination", profile.Name)
		}
		d.Protocol = strings.ToLower(strings.TrimSpace(d.Protocol))
		if d.Protocol != "" && d.Protocol != profile.Protocol {
			return fmt.Errorf("profile %q destination protocol %q does not match profile protocol %q", profile.Name, d.Protocol, profile.Protocol)
		}
		d.Protocol = profile.Protocol
		d.IP = append(net.IP(nil), d.IP...)
	}
	profile.HTTP.Body = append([]byte(nil), profile.HTTP.Body...)
	profile.HTTP.Headers = cloneMap(profile.HTTP.Headers)
	profile.Redis.Values = cloneMap(profile.Redis.Values)
	profile.Redis.Config = cloneMap(profile.Redis.Config)
	profile.Redis.CommandList = append([]string(nil), profile.Redis.CommandList...)
	profile.PostgreSQL.QueryResults = cloneMap(profile.PostgreSQL.QueryResults)

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.names[profile.Name]; exists {
		return fmt.Errorf("service profile %q is already registered", profile.Name)
	}
	r.names[profile.Name] = struct{}{}
	r.profiles = append(r.profiles, profile)
	return nil
}

func (r *ServiceProfileRegistry) Resolve(destination protocolhandler.Destination) (protocolhandler.ServiceProfile, error) {
	if destination.IP == nil || destination.IP.To16() == nil || destination.Port == 0 {
		return protocolhandler.ServiceProfile{}, ErrInvalidDestination
	}
	protocol := strings.ToLower(strings.TrimSpace(destination.Protocol))
	r.mu.RLock()
	defer r.mu.RUnlock()
	var found *protocolhandler.ServiceProfile
	for i := range r.profiles {
		profile := &r.profiles[i]
		if protocol != "" && profile.Protocol != protocol {
			continue
		}
		for _, candidate := range profile.Destinations {
			if candidate.Port == destination.Port && candidate.IP.Equal(destination.IP) {
				if found != nil {
					return protocolhandler.ServiceProfile{}, fmt.Errorf("%w: %s:%d", ErrAmbiguousDestination, destination.IP, destination.Port)
				}
				copy := cloneProfile(*profile)
				found = &copy
				break
			}
		}
	}
	if found == nil {
		return protocolhandler.ServiceProfile{}, fmt.Errorf("%w: %s:%d (%s)", ErrUnknownDestination, destination.IP, destination.Port, protocol)
	}
	return *found, nil
}

func cloneMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneProfile(in protocolhandler.ServiceProfile) protocolhandler.ServiceProfile {
	in.Destinations = append([]protocolhandler.Destination(nil), in.Destinations...)
	for i := range in.Destinations {
		in.Destinations[i].IP = append(net.IP(nil), in.Destinations[i].IP...)
	}
	in.HTTP.Body = append([]byte(nil), in.HTTP.Body...)
	in.HTTP.Headers = cloneMap(in.HTTP.Headers)
	in.Redis.Values = cloneMap(in.Redis.Values)
	in.Redis.Config = cloneMap(in.Redis.Config)
	in.Redis.CommandList = append([]string(nil), in.Redis.CommandList...)
	in.PostgreSQL.QueryResults = cloneMap(in.PostgreSQL.QueryResults)
	return in
}

type ProfiledStreamHandler interface {
	protocolhandler.StreamHandler
	HandleProfile(context.Context, protocolhandler.StreamSession, protocolhandler.ServiceProfile) error
}

// ProtocolDispatcher resolves an original destination and invokes its protocol
// handler. Unknown and ambiguous destinations are rejected without forwarding.
type ProtocolDispatcher struct {
	registry *ServiceProfileRegistry
	handlers map[string]protocolhandler.StreamHandler
	metrics  *Metrics
}

func NewProtocolDispatcher(registry *ServiceProfileRegistry, handlers ...protocolhandler.StreamHandler) (*ProtocolDispatcher, error) {
	if registry == nil {
		return nil, errors.New("service profile registry is required")
	}
	d := &ProtocolDispatcher{registry: registry, handlers: make(map[string]protocolhandler.StreamHandler)}
	for _, handler := range handlers {
		if handler == nil {
			return nil, errors.New("nil protocol handler")
		}
		protocol := strings.ToLower(strings.TrimSpace(handler.Protocol()))
		if protocol == "" {
			return nil, errors.New("protocol handler has empty protocol")
		}
		if _, ok := d.handlers[protocol]; ok {
			return nil, fmt.Errorf("handler for protocol %q already registered", protocol)
		}
		d.handlers[protocol] = handler
	}
	return d, nil
}

func (d *ProtocolDispatcher) Handle(ctx context.Context, session protocolhandler.StreamSession) error {
	profile, err := d.registry.Resolve(session.Destination)
	if err != nil {
		return err
	}
	handler, ok := d.handlers[profile.Protocol]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnsupportedProtocol, profile.Protocol)
	}
	started := time.Now()
	defer func() {
		if d.metrics != nil {
			d.metrics.dispatched(profile.Protocol, time.Since(started))
		}
	}()
	if profiled, ok := handler.(ProfiledStreamHandler); ok {
		return profiled.HandleProfile(ctx, session, profile)
	}
	return handler.Handle(ctx, session)
}
