package cilium

import (
	"context"
	"fmt"
	"log"
	"net/netip"
	"sync"
	"time"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const addressRefresh = 5 * time.Second

// EnvoyAddresses knows the addresses that Cilium's Envoy connects to the receiver from:
// the internal address of every node. They are part of the Pod range, but Cilium does not
// let a Pod use them.
type EnvoyAddresses struct {
	client client.Client

	mu     sync.Mutex
	known  map[netip.Addr]bool
	loaded time.Time
}

func NewEnvoyAddresses(kubeClient client.Client) *EnvoyAddresses {
	return &EnvoyAddresses{client: kubeClient}
}

// Contains says whether address belongs to an Envoy. For an unknown address it reads the
// nodes again, at most every few seconds, because a node may be new.
func (e *EnvoyAddresses) Contains(ctx context.Context, address netip.Addr) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.known[address] && time.Since(e.loaded) >= addressRefresh {
		e.loaded = time.Now()
		if known, err := e.load(ctx); err != nil {
			log.Printf("Error while reading the Envoy addresses: %v", err)
		} else {
			e.known = known
		}
	}
	return e.known[address]
}

func (e *EnvoyAddresses) load(ctx context.Context) (map[netip.Addr]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, addressRefresh)
	defer cancel()
	nodes := &ciliumv2.CiliumNodeList{}
	if err := e.client.List(ctx, nodes); err != nil {
		return nil, fmt.Errorf("list Cilium nodes: %w", err)
	}
	known := make(map[netip.Addr]bool)
	for _, node := range nodes.Items {
		for _, a := range node.Spec.Addresses {
			if ip, err := netip.ParseAddr(a.IP); err == nil && string(a.Type) == "CiliumInternalIP" {
				known[ip.Unmap()] = true
			}
		}
	}
	return known, nil
}
