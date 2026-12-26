package config

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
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
	ProfilesFile      string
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

	c.ProfilesFile = os.Getenv("DECEPTION_PROFILES_FILE")
	if c.ProfilesFile == "" {
		return nil, fmt.Errorf("DECEPTION_PROFILES_FILE is not set")
	}
	if c.Engine.Profiles, _, err = readProfiles(c.ProfilesFile); err != nil {
		return nil, err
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

// readProfiles also returns the content of the file and of the certificates it names, to
// notice changes.
func readProfiles(path string) ([]deception.ServiceProfile, string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("open deception profiles: %w", err)
	}
	var profiles []deception.ServiceProfile
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&profiles); err != nil {
		return nil, string(content), fmt.Errorf("read deception profiles %s: %w", path, err)
	}
	for _, p := range profiles {
		if p.TLS != nil {
			for _, name := range []string{p.TLS.CertFile, p.TLS.KeyFile} {
				part, _ := os.ReadFile(name) // the engine reports a missing file
				content = append(content, part...)
			}
		}
	}
	return profiles, string(content), nil
}

// reloadingEngine applies changes of the profiles file while the engine runs.
type reloadingEngine struct {
	*deception.Engine
	path  string
	every time.Duration
}

func (r reloadingEngine) Start(ctx context.Context) error {
	_, last, _ := readProfiles(r.path)
	if err := r.Engine.Start(ctx); err != nil {
		return err
	}
	go func() {
		ticker := time.NewTicker(r.every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			profiles, content, err := readProfiles(r.path)
			if content == last {
				continue
			}
			last = content
			if err == nil {
				err = r.Engine.Update(profiles)
			}
			if err != nil {
				log.Printf("deception: the changed profiles are not used: %v", err)
				continue
			}
			log.Printf("deception: using the changed profiles")
		}
	}()
	return nil
}

func valueOr(name, preset string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return preset
}
