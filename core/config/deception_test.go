package config

import (
	"testing"

	"github.com/sathwikshetty33/hydranet/core/deception"
)

func TestDeceptionServiceConfigRequiresExplicitMetadata(t *testing.T) {
	t.Setenv("DECEPTION_ENABLED", "true")
	t.Setenv("DECEPTION_METADATA", "")
	if _, err := newDeceptionServiceFromEnv(); err == nil {
		t.Fatal("expected metadata transport requirement")
	}
}

func TestDeceptionServiceConfigRequiresTrustedProxyRanges(t *testing.T) {
	t.Setenv("DECEPTION_ENABLED", "true")
	t.Setenv("DECEPTION_METADATA", "proxy-v2")
	t.Setenv("DECEPTION_TRUSTED_PROXY_CIDRS", "")
	if _, err := newDeceptionServiceFromEnv(); err == nil {
		t.Fatal("expected PROXY v2 trust range requirement")
	}
}

func TestDeceptionUpstreamRequiresExplicitServiceWhenEnabled(t *testing.T) {
	t.Setenv("DECEPTION_ENABLED", "true")
	t.Setenv("DECEPTION_UPSTREAM_NAMESPACE", "")
	t.Setenv("DECEPTION_UPSTREAM_SERVICE", "")
	t.Setenv("DECEPTION_UPSTREAM_PORT", "")
	if _, _, _, err := deceptionUpstreamFromEnv(); err == nil {
		t.Fatal("expected explicit Envoy upstream Service configuration")
	}
}

func TestDeceptionUpstreamParsesServiceSettings(t *testing.T) {
	t.Setenv("DECEPTION_ENABLED", "true")
	t.Setenv("DECEPTION_UPSTREAM_NAMESPACE", "hydranet-system")
	t.Setenv("DECEPTION_UPSTREAM_SERVICE", "deception-engine")
	t.Setenv("DECEPTION_UPSTREAM_PORT", "8080")
	namespace, service, port, err := deceptionUpstreamFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if namespace != "hydranet-system" || service != "deception-engine" || port != 8080 {
		t.Fatalf("unexpected upstream configuration: %s/%s:%d", namespace, service, port)
	}
}

func TestDeceptionServiceConfigBuildsProfiles(t *testing.T) {
	t.Setenv("DECEPTION_ENABLED", "true")
	t.Setenv("DECEPTION_METADATA", "proxy-v2")
	t.Setenv("DECEPTION_TRUSTED_PROXY_CIDRS", "127.0.0.0/8")
	t.Setenv("DECEPTION_ADDR", "127.0.0.1:0")
	t.Setenv("DECEPTION_PROFILES", `[{"name":"test-web","protocol":"http","destinations":[{"ip":"192.0.2.20","port":8080}],"http":{"status_code":202,"headers":{"X-Test":"yes"},"body":"hello"}}]`)
	service, err := newDeceptionServiceFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := service.(*deception.Service); !ok {
		t.Fatalf("unexpected service type %T", service)
	}
}
