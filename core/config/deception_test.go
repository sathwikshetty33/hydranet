package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sathwikshetty33/hydranet/core/deception"
)

func setDeceptionEnv(t *testing.T, profiles string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "profiles.json")
	if err := os.WriteFile(path, []byte(profiles), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DECEPTION_ENABLED", "true")
	t.Setenv("DECEPTION_PROFILES_FILE", path)
}

const webProfile = `[{"name": "web", "protocol": "http", "destinations": ["192.0.2.20:8080"], "settings": {"default": {"body": "hello"}}}]`

func TestDeceptionIsOffByDefault(t *testing.T) {
	for _, value := range []string{"", "false"} {
		t.Setenv("DECEPTION_ENABLED", value)
		if c, err := deceptionFromEnv(); c != nil || err != nil {
			t.Errorf("%q: %v, %v", value, c, err)
		}
	}
}

func TestDeceptionFromEnv(t *testing.T) {
	setDeceptionEnv(t, webProfile)
	c, err := deceptionFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	c.Engine.Metadata = deception.ProxyV2Adapter{}
	if _, err := deception.NewEngine(c.Engine); err != nil {
		t.Fatal(err)
	}
	if c.ReceiverNamespace != "hydranet-system" || c.ReceiverService != "hydranet-deception" || c.ReceiverPort != 8080 {
		t.Errorf("receiver %s/%s:%d", c.ReceiverNamespace, c.ReceiverService, c.ReceiverPort)
	}
}

func TestDeceptionRejectsBadSettings(t *testing.T) {
	for name, value := range map[string]string{
		"DECEPTION_ENABLED": "maybe", "DECEPTION_PROFILES_FILE": "/does/not/exist",
		"DECEPTION_SERVICE_PORT": "70000", "DECEPTION_MAX_CONNECTIONS": "many", "DECEPTION_IDLE_TIMEOUT": "60",
	} {
		t.Run(name, func(t *testing.T) {
			setDeceptionEnv(t, webProfile)
			t.Setenv(name, value)
			if _, err := deceptionFromEnv(); err == nil {
				t.Errorf("%q was accepted", value)
			}
		})
	}
	setDeceptionEnv(t, `[{"name": "web", "protocl": "http"}]`)
	if _, err := deceptionFromEnv(); err == nil {
		t.Error("a typing mistake in the profiles was accepted")
	}
}

func TestLabProfiles(t *testing.T) {
	setDeceptionEnv(t, webProfile)
	t.Setenv("DECEPTION_PROFILES_FILE", "../../k8s/deception/profiles.json")
	c, err := deceptionFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deception.NewRegistry(c.Engine.Profiles); err != nil {
		t.Fatal(err)
	}
}
