package kubernetes

import (
	"context"
	"fmt"
	"net/netip"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/sathwikshetty33/hydranet/core/deception"
)

func slice(namespace, service, suffix string, ports map[string]int32, addresses ...string) *discoveryv1.EndpointSlice {
	s := &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: service + suffix,
		Labels: map[string]string{discoveryv1.LabelServiceName: service}}}
	for name, port := range ports {
		s.Ports = append(s.Ports, discoveryv1.EndpointPort{Name: &name, Port: &port})
	}
	for _, a := range addresses {
		s.Endpoints = append(s.Endpoints, discoveryv1.Endpoint{Addresses: []string{a}})
	}
	return s
}

func TestEndpointsFollowChanges(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := fake.NewClientset(
		slice("shop", "api", "-1", map[string]int32{"http": 8080}, "10.1.0.1", "10.1.0.2"),
		slice("shop", "api", "-2", map[string]int32{"http": 8080}, "10.1.0.3"),
		slice("other", "api", "-1", map[string]int32{"http": 8080}, "10.9.9.9"),
		slice("shop", "db", "-1", map[string]int32{"sql": 5432, "metrics": 9100}, "10.1.0.4"),
	)
	api, db, unclear := deception.ServicePort{Namespace: "shop", Name: "api"}, deception.ServicePort{Namespace: "shop", Name: "db", Port: "sql"},
		deception.ServicePort{Namespace: "shop", Name: "db"}
	updates := make(chan map[deception.ServicePort][]netip.AddrPort, 10)
	if err := (Endpoints{client}).Watch(ctx, []deception.ServicePort{api, db, unclear}, func(m map[deception.ServicePort][]netip.AddrPort) { updates <- m }); err != nil {
		t.Fatal(err)
	}
	first := <-updates
	if got := fmt.Sprint(first[api], first[db], first[unclear]); got != "[10.1.0.1:8080 10.1.0.2:8080 10.1.0.3:8080] [10.1.0.4:5432] []" {
		t.Error(got)
	}
	// A Pod is replaced.
	if _, err := client.DiscoveryV1().EndpointSlices("shop").Update(ctx, slice("shop", "db", "-1", map[string]int32{"sql": 5432}, "10.1.0.77"), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case next := <-updates:
		if got := fmt.Sprint(next[db]); got != "[10.1.0.77:5432]" {
			t.Error(got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the change was not seen")
	}
}

func TestPodNames(t *testing.T) {
	pod := func(name string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: name}, Status: corev1.PodStatus{PodIP: "10.1.0.5", Phase: phase}}
	}
	client := fake.NewClientset(pod("a-old-job", corev1.PodSucceeded), pod("api", corev1.PodRunning), pod("z-old-job", corev1.PodFailed))
	names := NewPodNames(client)
	for range 3 {
		if got := names.Find(context.Background(), netip.MustParseAddr("10.1.0.5")); got != "shop/api" {
			t.Errorf("got %q", got)
		}
	}
	if n := len(client.Actions()); n != 1 {
		t.Errorf("%d requests to the cluster for one address", n)
	}
}
