package deception

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
	"github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers/http"
	"github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers/mysql"
	"github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers/postgres"
	"github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers/redis"
)

// ServiceProfile describes one service that the engine imitates.
type ServiceProfile struct {
	Name string `json:"name"`
	// Service is a Kubernetes Service as namespace/name. The engine follows its Pods.
	Service string `json:"service"`
	// Port is the name of the Service's port. It is needed if there are several.
	Port string `json:"port"`
	// Destinations are fixed ip:port pairs as Envoy reports them: for a Service these are
	// the addresses of its Pods. They go before the Pods of a Service.
	Destinations []netip.AddrPort `json:"destinations"`
	Protocol     string           `json:"protocol"`
	TLS          *Certificate     `json:"tls"` // nil: the service does not speak TLS
	// Settings belong to the protocol: the handshake and the answers.
	Settings json.RawMessage `json:"settings"`
}

// Certificate names the PEM files of a certificate made for the imitation. Do not use the
// one of the real service.
type Certificate struct {
	CertFile string `json:"cert_file"`
	KeyFile  string `json:"key_file"`
}

// ServicePort is one port of a Kubernetes Service. Port may be empty if there is only one.
type ServicePort struct{ Namespace, Name, Port string }

// EndpointWatcher follows the addresses of the Pods behind Services. Watch calls update
// with all addresses before it returns and after every change, one call at a time, until
// ctx ends.
type EndpointWatcher interface {
	Watch(ctx context.Context, services []ServicePort, update func(map[ServicePort][]netip.AddrPort)) error
}

// protocols creates the handler of a profile from its settings. A new protocol needs one
// entry here and its own package.
var protocols = map[string]func(json.RawMessage) (protocolhandler.StreamHandler, error){
	"http":     http.New,
	"mysql":    mysql.New,
	"postgres": postgres.New,
	"redis":    redis.New,
}

type service struct {
	name    string
	handler protocolhandler.StreamHandler
	tls     *tls.Config
}

// Registry finds the service of a destination.
type Registry struct {
	services map[netip.AddrPort]service // the fixed destinations
	followed []followed                 // in the order of the profiles
	pods     atomic.Pointer[map[netip.AddrPort]service]
}

type followed struct {
	port    ServicePort
	service service
}

func NewRegistry(profiles []ServiceProfile) (*Registry, error) {
	if len(profiles) == 0 {
		return nil, errors.New("at least one service profile is required")
	}
	r := &Registry{services: make(map[netip.AddrPort]service)}
	var names []string
	for _, p := range profiles {
		if p.Name == "" || slices.Contains(names, p.Name) {
			return nil, fmt.Errorf("profile name %q is empty or used twice", p.Name)
		}
		names = append(names, p.Name)
		newHandler, ok := protocols[p.Protocol]
		if !ok {
			return nil, fmt.Errorf("profile %q: unsupported protocol %q", p.Name, p.Protocol)
		}
		handler, err := newHandler(p.Settings)
		if err != nil {
			return nil, fmt.Errorf("profile %q: %w", p.Name, err)
		}
		imitation := service{name: p.Name, handler: handler}
		if p.TLS != nil {
			certificate, err := tls.LoadX509KeyPair(p.TLS.CertFile, p.TLS.KeyFile)
			if err != nil {
				return nil, fmt.Errorf("profile %q: load the certificate: %w", p.Name, err)
			}
			imitation.tls = &tls.Config{Certificates: []tls.Certificate{certificate}}
		}
		if p.Service != "" {
			namespace, name, ok := strings.Cut(p.Service, "/")
			if !ok || namespace == "" || name == "" || strings.Contains(name, "/") {
				return nil, fmt.Errorf("profile %q: service %q is not namespace/name", p.Name, p.Service)
			}
			port := ServicePort{namespace, name, p.Port}
			if slices.ContainsFunc(r.followed, func(f followed) bool { return f.port == port }) {
				return nil, fmt.Errorf("profile %q: another profile has service %s", p.Name, p.Service)
			}
			r.followed = append(r.followed, followed{port, imitation})
		} else if len(p.Destinations) == 0 {
			return nil, fmt.Errorf("profile %q has no service and no destinations", p.Name)
		}
		for _, destination := range p.Destinations {
			key := unmap(destination)
			if !key.IsValid() || key.Port() == 0 {
				return nil, fmt.Errorf("profile %q: invalid destination %q", p.Name, destination)
			}
			if other, ok := r.services[key]; ok {
				return nil, fmt.Errorf("profiles %q and %q both have destination %s", other.name, p.Name, key)
			}
			r.services[key] = imitation
		}
	}
	return r, nil
}

func (r *Registry) find(destination netip.AddrPort) (service, bool) {
	key := unmap(destination)
	if s, ok := r.services[key]; ok {
		return s, true
	}
	if pods := r.pods.Load(); pods != nil {
		s, ok := (*pods)[key]
		return s, ok
	}
	return service{}, false
}

// ports are the Services to follow.
func (r *Registry) ports() []ServicePort {
	var ports []ServicePort
	for _, f := range r.followed {
		ports = append(ports, f.port)
	}
	return ports
}

// update replaces the addresses of the followed Services. If two of them share a Pod and
// port, the first profile answers.
func (r *Registry) update(addresses map[ServicePort][]netip.AddrPort) {
	pods := make(map[netip.AddrPort]service)
	for _, f := range r.followed {
		for _, a := range addresses[f.port] {
			if _, ok := pods[unmap(a)]; !ok {
				pods[unmap(a)] = f.service
			}
		}
	}
	r.pods.Store(&pods)
}

// unmap turns an IPv4 address in IPv6 form into plain IPv4.
func unmap(a netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
}
