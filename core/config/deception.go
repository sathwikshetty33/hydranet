package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sathwikshetty33/hydranet/core/deception"
)

// deceptionConfig is the engine's configuration and the Service that Envoy sends
// redirected traffic to. Every agent runs the engine behind that Service. NewHydranetAgent
// adds the parts that need the cluster.
type deceptionConfig struct {
	Engine            deception.Config
	ReceiverNamespace string
	ReceiverService   string
	ReceiverPort      int32
}

// deceptionFromEnv reads the DECEPTION_* variables (core/deception/README.md). It returns
// nil if the engine is off.
func deceptionFromEnv() (*deceptionConfig, error) {
	if value := os.Getenv("DECEPTION_ENABLED"); value == "" {
		return nil, nil
	} else if on, err := strconv.ParseBool(value); err != nil {
		return nil, fmt.Errorf("parse DECEPTION_ENABLED: %w", err)
	} else if !on {
		return nil, nil
	}

	c := &deceptionConfig{
		ReceiverNamespace: valueOr("DECEPTION_SERVICE_NAMESPACE", "hydranet-system"),
		ReceiverService:   valueOr("DECEPTION_SERVICE_NAME", "hydranet-deception"),
		Engine:            deception.Config{Address: valueOr("DECEPTION_ADDR", ":8080")},
	}
	port, err := strconv.ParseUint(valueOr("DECEPTION_SERVICE_PORT", "8080"), 10, 16)
	if err != nil || port == 0 {
		return nil, fmt.Errorf("DECEPTION_SERVICE_PORT must be between 1 and 65535")
	}
	c.ReceiverPort = int32(port)

	path := os.Getenv("DECEPTION_PROFILES_FILE")
	if path == "" {
		return nil, fmt.Errorf("DECEPTION_PROFILES_FILE is not set")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open deception profiles: %w", err)
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c.Engine.Profiles); err != nil {
		return nil, fmt.Errorf("read deception profiles %s: %w", path, err)
	}

	for _, limit := range []struct {
		name   string
		preset int
		out    *int
	}{
		{"DECEPTION_MAX_CONNECTIONS", 256, &c.Engine.MaxConnections},
		{"DECEPTION_MAX_CONNECTIONS_PER_SOURCE", 32, &c.Engine.MaxConnectionsPerSource},
	} {
		if *limit.out, err = strconv.Atoi(valueOr(limit.name, strconv.Itoa(limit.preset))); err != nil {
			return nil, fmt.Errorf("parse %s: %w", limit.name, err)
		}
	}
	for _, limit := range []struct {
		name, preset string
		out          *time.Duration
	}{
		{"DECEPTION_IDLE_TIMEOUT", "60s", &c.Engine.IdleTimeout},
		{"DECEPTION_SESSION_TIMEOUT", "15m", &c.Engine.SessionTimeout},
	} {
		if *limit.out, err = time.ParseDuration(valueOr(limit.name, limit.preset)); err != nil {
			return nil, fmt.Errorf("parse %s: %w", limit.name, err)
		}
	}
	return c, nil
}

func valueOr(name, preset string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return preset
}
