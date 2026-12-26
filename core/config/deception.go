package config

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sathwikshetty33/hydranet/core/deception"
	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

type profileConfig struct {
	Name         string `json:"name"`
	Protocol     string `json:"protocol"`
	Destinations []struct {
		IP   string `json:"ip"`
		Port uint16 `json:"port"`
	} `json:"destinations"`
	HTTP struct {
		StatusCode int               `json:"status_code"`
		Headers    map[string]string `json:"headers"`
		Body       string            `json:"body"`
	} `json:"http"`
	Redis struct {
		Info     string            `json:"info"`
		Values   map[string]string `json:"values"`
		Config   map[string]string `json:"config"`
		Commands []string          `json:"commands"`
	} `json:"redis"`
	PostgreSQL struct {
		Username         string            `json:"username"`
		Database         string            `json:"database"`
		AuthenticationOK bool              `json:"authentication_ok"`
		ServerVersion    string            `json:"server_version"`
		QueryResults     map[string]string `json:"query_results"`
	} `json:"postgresql"`
}

func newDeceptionServiceFromEnv() (deception.DeceptionService, error) {
	enabled, err := deceptionEnabledFromEnv()
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, nil
	}

	metadataName := strings.ToLower(strings.TrimSpace(os.Getenv("DECEPTION_METADATA")))
	var metadata deception.MetadataAdapter
	switch metadataName {
	case "proxy-v2":
		trustedProxyCIDRs := strings.Split(os.Getenv("DECEPTION_TRUSTED_PROXY_CIDRS"), ",")
		trustedProxies := make([]*net.IPNet, 0, len(trustedProxyCIDRs))
		for _, rawCIDR := range trustedProxyCIDRs {
			cidr := strings.TrimSpace(rawCIDR)
			if cidr == "" {
				continue
			}
			_, network, parseErr := net.ParseCIDR(cidr)
			if parseErr != nil {
				return nil, fmt.Errorf("parse DECEPTION_TRUSTED_PROXY_CIDRS entry %q: %w", cidr, parseErr)
			}
			trustedProxies = append(trustedProxies, network)
		}
		if len(trustedProxies) == 0 {
			return nil, fmt.Errorf("DECEPTION_METADATA=proxy-v2 requires DECEPTION_TRUSTED_PROXY_CIDRS")
		}
		metadata = deception.ProxyV2Adapter{TrustedProxies: trustedProxies}
	case "":
		return nil, fmt.Errorf("DECEPTION_ENABLED requires DECEPTION_METADATA; no metadata transport is assumed")
	default:
		return nil, fmt.Errorf("unsupported DECEPTION_METADATA %q", metadataName)
	}

	profilesJSON := os.Getenv("DECEPTION_PROFILES")
	if strings.TrimSpace(profilesJSON) == "" {
		return nil, fmt.Errorf("DECEPTION_ENABLED requires DECEPTION_PROFILES JSON")
	}
	var raw []profileConfig
	if err := json.Unmarshal([]byte(profilesJSON), &raw); err != nil {
		return nil, fmt.Errorf("parse DECEPTION_PROFILES: %w", err)
	}
	profiles := make([]protocolhandler.ServiceProfile, 0, len(raw))
	for _, item := range raw {
		profile := protocolhandler.ServiceProfile{Name: item.Name, Protocol: item.Protocol}
		for _, dst := range item.Destinations {
			ip := net.ParseIP(dst.IP)
			if ip == nil {
				return nil, fmt.Errorf("profile %q has invalid destination IP %q", item.Name, dst.IP)
			}
			profile.Destinations = append(profile.Destinations, protocolhandler.Destination{IP: ip, Port: dst.Port})
		}
		profile.HTTP = protocolhandler.HTTPResponseProfile{StatusCode: item.HTTP.StatusCode, Headers: item.HTTP.Headers, Body: []byte(item.HTTP.Body)}
		profile.Redis = protocolhandler.RedisResponseProfile{Info: item.Redis.Info, Values: item.Redis.Values, Config: item.Redis.Config, CommandList: item.Redis.Commands}
		profile.PostgreSQL = protocolhandler.PostgreSQLResponseProfile{Username: item.PostgreSQL.Username, Database: item.PostgreSQL.Database, AuthenticationOK: item.PostgreSQL.AuthenticationOK, ServerVersion: item.PostgreSQL.ServerVersion, QueryResults: item.PostgreSQL.QueryResults}
		profiles = append(profiles, profile)
	}

	address := os.Getenv("DECEPTION_ADDR")
	if address == "" {
		address = ":8080"
	}
	maxConnections := 256
	if value := os.Getenv("DECEPTION_MAX_CONNECTIONS"); value != "" {
		maxConnections, err = strconv.Atoi(value)
		if err != nil {
			return nil, fmt.Errorf("parse DECEPTION_MAX_CONNECTIONS: %w", err)
		}
	}
	connTimeout := 30 * time.Second
	if value := os.Getenv("DECEPTION_CONN_TIMEOUT"); value != "" {
		connTimeout, err = time.ParseDuration(value)
		if err != nil {
			return nil, fmt.Errorf("parse DECEPTION_CONN_TIMEOUT: %w", err)
		}
	}
	return deception.NewService(deception.ServiceConfig{
		Address: address, MaxConnections: maxConnections, ConnTimeout: connTimeout,
		Metadata: metadata, Profiles: profiles,
	})
}

func deceptionEnabledFromEnv() (bool, error) {
	value := strings.TrimSpace(os.Getenv("DECEPTION_ENABLED"))
	if value == "" {
		return false, nil
	}
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("parse DECEPTION_ENABLED: %w", err)
	}
	return enabled, nil
}

func deceptionUpstreamFromEnv() (namespace, service string, port int32, err error) {
	enabled, err := deceptionEnabledFromEnv()
	if err != nil || !enabled {
		return "", "", 0, err
	}
	namespace = strings.TrimSpace(os.Getenv("DECEPTION_UPSTREAM_NAMESPACE"))
	service = strings.TrimSpace(os.Getenv("DECEPTION_UPSTREAM_SERVICE"))
	portText := strings.TrimSpace(os.Getenv("DECEPTION_UPSTREAM_PORT"))
	if namespace == "" || service == "" || portText == "" {
		return "", "", 0, fmt.Errorf("DECEPTION_ENABLED requires DECEPTION_UPSTREAM_NAMESPACE, DECEPTION_UPSTREAM_SERVICE, and DECEPTION_UPSTREAM_PORT")
	}
	port64, parseErr := strconv.ParseInt(portText, 10, 32)
	if parseErr != nil || port64 < 1 || port64 > 65535 {
		return "", "", 0, fmt.Errorf("DECEPTION_UPSTREAM_PORT must be between 1 and 65535")
	}
	return namespace, service, int32(port64), nil
}
