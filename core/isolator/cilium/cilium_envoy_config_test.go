package cilium

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestDesiredCCECAddsPROXYProtocolV2UpstreamTransport(t *testing.T) {
	manager := &CiliumEnvoyConfigManager{config: EnvoyConfig{
		ReceiverNamespace: "hydranet-system",
		ReceiverService:   "deception-engine",
		ReceiverPort:      8080,
	}}
	resource := manager.desired()
	resources, found, err := unstructured.NestedSlice(resource.Object, "spec", "resources")
	if err != nil || !found {
		t.Fatalf("read CCEC resources: found=%t err=%v", found, err)
	}

	cluster, ok := resources[1].(map[string]interface{})
	if !ok {
		t.Fatalf("cluster resource has type %T", resources[1])
	}
	transport, ok := cluster["transport_socket"].(map[string]interface{})
	if !ok {
		t.Fatal("receiver EDS cluster has no transport_socket")
	}
	if transport["name"] != ProxyProtocolUpstreamTransport {
		t.Fatalf("transport name=%v", transport["name"])
	}
	typed, ok := transport["typed_config"].(map[string]interface{})
	if !ok {
		t.Fatalf("upstream transport typed_config has type %T", transport["typed_config"])
	}
	if typed["@type"] != "type.googleapis.com/envoy.extensions.transport_sockets.proxy_protocol.v3.ProxyProtocolUpstreamTransport" {
		t.Fatalf("unexpected transport type URL: %v", typed["@type"])
	}
	proxyConfig, ok := typed["config"].(map[string]interface{})
	if !ok || proxyConfig["version"] != "V2" {
		t.Fatalf("PROXY protocol config=%v", typed["config"])
	}
	inner, ok := typed["transport_socket"].(map[string]interface{})
	if !ok || inner["name"] != "envoy.transport_sockets.raw_buffer" {
		t.Fatalf("unexpected inner transport socket: %v", typed["transport_socket"])
	}
}

func TestValidateExistingRequiresMetadataTransportUpdate(t *testing.T) {
	manager := &CiliumEnvoyConfigManager{config: EnvoyConfig{
		ReceiverNamespace: "hydranet-system", ReceiverService: "deception-engine", ReceiverPort: 8080,
	}}
	existing := manager.desired()
	resources, _, _ := unstructured.NestedSlice(existing.Object, "spec", "resources")
	cluster := resources[1].(map[string]interface{})
	delete(cluster, "transport_socket")
	if err := unstructured.SetNestedSlice(existing.Object, resources, "spec", "resources"); err != nil {
		t.Fatal(err)
	}
	if err := validateExisting(existing, manager.desired()); err == nil {
		t.Fatal("expected old receiver cluster without PROXY v2 transport to be rejected")
	}
}

func TestEnsureUpgradesExactLegacyCCEC(t *testing.T) {
	old := &CiliumEnvoyConfigManager{config: EnvoyConfig{
		ReceiverNamespace: DefaultReceiverNamespace, ReceiverService: DefaultReceiverService, ReceiverPort: DefaultReceiverPort,
	}}
	engine := &CiliumEnvoyConfigManager{config: EnvoyConfig{
		ReceiverNamespace: "hydranet-system", ReceiverService: "deception-engine", ReceiverPort: 8080,
	}}
	for _, legacy := range []*unstructured.Unstructured{engine.desiredWithoutProxyProtocol(), old.desiredWithoutProxyProtocol(), old.desired()} {
		testUpgrade(t, legacy)
	}
}

func testUpgrade(t *testing.T, legacy *unstructured.Unstructured) {
	t.Helper()
	manager := &CiliumEnvoyConfigManager{config: EnvoyConfig{
		ReceiverNamespace: "hydranet-system", ReceiverService: "deception-engine", ReceiverPort: 8080,
	}}
	manager.client = fake.NewClientBuilder().WithObjects(legacy).Build()
	if err := manager.Ensure(context.Background()); err != nil {
		t.Fatalf("upgrade legacy CCEC: %v", err)
	}
	updated := ccecObject()
	if err := manager.client.Get(context.Background(), types.NamespacedName{Name: SharedConfigName}, updated); err != nil {
		t.Fatal(err)
	}
	if err := validateExisting(updated, manager.desired()); err != nil {
		t.Fatalf("updated CCEC does not match desired: %v", err)
	}
}

func TestEnsureRefusesUnrelatedCCECDrift(t *testing.T) {
	manager := &CiliumEnvoyConfigManager{config: EnvoyConfig{
		ReceiverNamespace: "hydranet-system", ReceiverService: "deception-engine", ReceiverPort: 8080,
	}}
	unrelated := manager.desiredWithoutProxyProtocol()
	unrelated.Object["spec"] = map[string]interface{}{"resources": []interface{}{map[string]interface{}{"name": "operator-custom"}}}
	manager.client = fake.NewClientBuilder().WithObjects(unrelated).Build()
	err := manager.Ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("expected unrelated CCEC drift to be rejected, got %v", err)
	}
	unchanged := ccecObject()
	if err := manager.client.Get(context.Background(), types.NamespacedName{Name: SharedConfigName}, unchanged); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := unstructured.NestedFieldNoCopy(unchanged.Object, "spec", "resources"); !found {
		t.Fatal("existing unrelated CCEC was modified")
	}
}
