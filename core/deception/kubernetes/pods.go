package kubernetes

import (
	"context"
	"log"
	"net/netip"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	remember      = 30 * time.Second // another Pod can get the address later
	lookupTimeout = 3 * time.Second
	maxRemembered = 1000
)

// PodNames finds the Pod of an address.
type PodNames struct {
	client kubernetes.Interface

	mu    sync.Mutex
	known map[netip.Addr]podName
}

type podName struct {
	name string
	read time.Time
}

func NewPodNames(client kubernetes.Interface) *PodNames {
	return &PodNames{client: client, known: make(map[netip.Addr]podName)}
}

// Find returns namespace/name, or nothing if there is no such Pod.
func (p *PodNames) Find(ctx context.Context, address netip.Addr) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if known, ok := p.known[address]; ok && time.Since(known.read) < remember {
		return known.name
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	pods, err := p.client.CoreV1().Pods("").List(ctx, metav1.ListOptions{FieldSelector: "status.podIP=" + address.String()})
	name := ""
	if err != nil {
		log.Printf("deception: find the Pod of %s: %v", address, err)
	} else {
		for _, pod := range pods.Items {
			// A finished Pod keeps its address in the status.
			if pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed && !pod.Spec.HostNetwork {
				name = pod.Namespace + "/" + pod.Name
			}
		}
	}
	if len(p.known) >= maxRemembered {
		clear(p.known)
	}
	p.known[address] = podName{name, time.Now()}
	return name
}
