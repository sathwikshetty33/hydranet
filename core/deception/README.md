# Deception Engine connection metadata

The shared Cilium Envoy upstream cluster is configured by
`core/isolator/cilium/CiliumEnvoyConfigManager`. It wraps its raw TCP upstream
transport with Envoy's PROXY Protocol v2 upstream transport. Envoy sends the
PROXY header before the untouched application byte stream. The receiver parses
the header and returns a buffered connection so application bytes already read
alongside the header remain available to the selected protocol handler.

The destination reported by the redirect path is the backend endpoint IP and
port observed by Cilium/Envoy. For a ClusterIP Service, that can be a backend
Pod address rather than the Service ClusterIP. Configure every eligible
backend endpoint in a profile's `destinations`; multiple endpoint mappings can
point to the same profile.

PROXY headers are accepted only from addresses in
`DECEPTION_TRUSTED_PROXY_CIDRS`, a comma-separated list of CIDRs. Set this to
the actual Cilium Envoy upstream source ranges in the deployment and restrict
network access to the receiver to the same trusted proxy path. A missing or
nonmatching CIDR rejects the connection. The receiver never falls back to its
socket-local address as the intercepted destination.

Example environment configuration:

```text
DECEPTION_ENABLED=true
DECEPTION_METADATA=proxy-v2
DECEPTION_TRUSTED_PROXY_CIDRS=<Cilium-Envoy-source-CIDR>
DECEPTION_UPSTREAM_NAMESPACE=hydranet-system
DECEPTION_UPSTREAM_SERVICE=deception-engine
DECEPTION_UPSTREAM_PORT=8080
DECEPTION_ADDR=:8080
DECEPTION_PROFILES=[{"name":"web","protocol":"http","destinations":[{"ip":"10.42.1.27","port":8080}],"http":{"status_code":200,"headers":{"Content-Type":"text/plain"},"body":"synthetic response"}}]
```

The CCEC manager migrates only the exact prior HydraNet-generated CCEC shape
by adding the upstream transport. Any unrelated or manually changed CCEC
continues to fail validation instead of being overwritten. The CCEC must be
realized by Cilium before enabling the engine with `DECEPTION_METADATA=proxy-v2`.
When the engine is enabled, the `DECEPTION_UPSTREAM_*` values are required;
the previous test echo Service is never selected implicitly. The upstream
Service must route to HydraNet Deception Engine instances that listen on the
configured `DECEPTION_ADDR` port.
