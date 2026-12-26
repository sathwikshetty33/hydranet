package cilium

import (
	"context"
	"net/netip"
	"testing"
	"time"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func node(name, internal, cilium string) *ciliumv2.CiliumNode {
	n := &ciliumv2.CiliumNode{ObjectMeta: metav1.ObjectMeta{Name: name}}
	n.Spec.Addresses = []ciliumv2.NodeAddress{{Type: "InternalIP", IP: internal}, {Type: "CiliumInternalIP", IP: cilium}}
	return n
}

func TestEnvoyAddresses(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := ciliumv2.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(node("a", "192.0.2.1", "10.0.0.1")).Build()
	e, ctx := NewEnvoyAddresses(kube), context.Background()
	if !e.Contains(ctx, netip.MustParseAddr("10.0.0.1")) {
		t.Error("the Envoy of node a is unknown")
	}
	for _, other := range []string{"192.0.2.1", "10.0.0.77", "10.0.1.1"} {
		if e.Contains(ctx, netip.MustParseAddr(other)) {
			t.Errorf("%s was accepted", other)
		}
	}
	if err := kube.Create(ctx, node("b", "192.0.2.2", "10.0.1.1")); err != nil {
		t.Fatal(err)
	}
	e.loaded = time.Now().Add(-addressRefresh)
	if !e.Contains(ctx, netip.MustParseAddr("10.0.1.1")) {
		t.Error("the Envoy of a new node is unknown")
	}
}
