// Package kubernetes tells the deception engine about the Pods of the cluster.
package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	"github.com/sathwikshetty33/hydranet/core/deception"
)

const syncTimeout = 30 * time.Second

// Endpoints follows EndpointSlices, which list the Pod addresses and ports of a Service.
type Endpoints struct{ Client kubernetes.Interface }

var _ deception.EndpointWatcher = Endpoints{}

func (e Endpoints) Watch(ctx context.Context, services []deception.ServicePort, update func(map[deception.ServicePort][]netip.AddrPort)) error {
	var names []string
	for _, s := range services {
		names = append(names, s.Name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	factory := informers.NewSharedInformerFactoryWithOptions(e.Client, 0, informers.WithTweakListOptions(func(o *metav1.ListOptions) {
		o.LabelSelector = discoveryv1.LabelServiceName + " in (" + strings.Join(names, ",") + ")"
	}))
	informer := factory.Discovery().V1().EndpointSlices()
	changed := make(chan struct{}, 1)
	notify := func() {
		select {
		case changed <- struct{}{}:
		default: // the coming update includes this change
		}
	}
	if _, err := informer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { notify() },
		UpdateFunc: func(any, any) { notify() },
		DeleteFunc: func(any) { notify() },
	}); err != nil {
		return err
	}
	factory.Start(ctx.Done())
	syncCtx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	if !cache.WaitForCacheSync(syncCtx.Done(), informer.Informer().HasSynced) {
		return errors.New("the EndpointSlices could not be read in time")
	}

	last := ""
	refresh := func() {
		var endpointSlices []*discoveryv1.EndpointSlice
		for _, o := range informer.Informer().GetStore().List() {
			endpointSlices = append(endpointSlices, o.(*discoveryv1.EndpointSlice))
		}
		found := make(map[deception.ServicePort][]netip.AddrPort)
		var summary []string
		for _, s := range services {
			addresses, err := addressesOf(s, endpointSlices)
			if err != nil {
				log.Printf("deception: %v", err)
			}
			found[s] = addresses
			summary = append(summary, fmt.Sprintf("%s/%s %v", s.Namespace, s.Name, addresses))
		}
		if text := strings.Join(summary, ", "); text != last {
			last = text
			log.Printf("deception: imitated addresses: %s", text)
			update(found)
		}
	}
	refresh()
	go func() {
		for {
			select {
			case <-changed:
				refresh()
			case <-ctx.Done():
				return
			}
		}
	}()
	return nil
}

// addressesOf also returns Pods that are not ready: a headless Service or an old
// connection can still lead to them.
func addressesOf(service deception.ServicePort, endpointSlices []*discoveryv1.EndpointSlice) ([]netip.AddrPort, error) {
	var addresses []netip.AddrPort
	ports := make(map[string]bool)
	for _, slice := range endpointSlices {
		if slice.Namespace != service.Namespace || slice.Labels[discoveryv1.LabelServiceName] != service.Name {
			continue
		}
		for _, port := range slice.Ports {
			name := ""
			if port.Name != nil {
				name = *port.Name
			}
			if port.Port == nil || port.Protocol != nil && *port.Protocol != corev1.ProtocolTCP || service.Port != "" && name != service.Port {
				continue
			}
			ports[name] = true
			for _, endpoint := range slice.Endpoints {
				for _, a := range endpoint.Addresses {
					if ip, err := netip.ParseAddr(a); err == nil {
						addresses = append(addresses, netip.AddrPortFrom(ip.Unmap(), uint16(*port.Port)))
					}
				}
			}
		}
	}
	if len(ports) > 1 {
		return nil, fmt.Errorf("service %s/%s has several ports: name one in its profile", service.Namespace, service.Name)
	}
	slices.SortFunc(addresses, netip.AddrPort.Compare)
	return slices.Compact(addresses), nil
}
