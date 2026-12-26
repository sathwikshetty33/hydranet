# Cilium 1.20.5 CCEC EDS source trace

Installed image: `quay.io/cilium/cilium:v1.20.5` (confirmed from both running Cilium pods). Local source is the Go module `/home/azureuser/go/pkg/mod/github.com/cilium/cilium@v1.20.5`.

1. `pkg/ciliumenvoyconfig/controller.go`, `backendProcessor.process`, lines 404–420: CCEC backend EDS gets the Service and associated backends, then calls `computeLoadAssignments(..., bs.writer.SelectBackends(wtxn, bes, svc, nil))`. The `nil` frontend is significant.
2. `pkg/loadbalancer/writer/writer.go`, `DefaultSelectBackends`, lines 512–519: with `fe == nil`, the selector sets `onlyLocal` from `svc.ExtTrafficPolicy == Local`. It does not inspect `svc.IntTrafficPolicy` in that path.
3. `pkg/loadbalancer/writer/writer.go`, lines 909–912 and `shouldUseLocalBackends`: the internal policy is consulted when an actual frontend is provided; ClusterIP frontend paths may select local backends.
4. `pkg/loadbalancer/reflectors/conversions.go`, lines 135–145: Kubernetes `externalTrafficPolicy` and `internalTrafficPolicy` are separately converted into `ExtTrafficPolicy` and `IntTrafficPolicy`. Thus the CCEC call site above does receive the Local value but its nil-frontend selection path does not use it.

Version-pinned upstream references:
- https://github.com/cilium/cilium/blob/v1.20.5/pkg/ciliumenvoyconfig/controller.go#L404-L420
- https://github.com/cilium/cilium/blob/v1.20.5/pkg/loadbalancer/writer/writer.go#L512-L519
- https://github.com/cilium/cilium/blob/v1.20.5/pkg/loadbalancer/writer/writer.go#L909-L912
- https://github.com/cilium/cilium/blob/v1.20.5/pkg/loadbalancer/reflectors/conversions.go#L135-L145

Source conclusion to verify at runtime: CCEC-managed EDS should include all active Service backends when `externalTrafficPolicy: Cluster`, and setting `internalTrafficPolicy: Local` alone should not restrict CCEC EDS to the local node. This is distinct from kube-proxy replacement's handling of ordinary ClusterIP traffic.

## Original source address behavior (Cilium 1.20.5)

5. `pkg/proxy/cell.go`, lines 66–75: the Envoy proxy integration defaults `proxy-use-original-source-address` to `true`.
6. `pkg/proxy/envoyproxy.go`, lines 57–62: Cilium passes that setting to egress policy listeners when creating the listener.
7. `pkg/ciliumenvoyconfig/cec_resource_parser.go`, lines 1058–1080: CEC and CCEC metadata may override the behavior with the `cec.cilium.io/use-original-source-address` annotation; absence defaults to `true`.
8. `pkg/ciliumenvoyconfig/cec_resource_parser.go`, lines 636–648: the parser documents that original source addresses can cause return traffic to miss the node hosting the upstream connection.

Version-pinned references:
- https://github.com/cilium/cilium/blob/v1.20.5/pkg/proxy/cell.go#L66-L75
- https://github.com/cilium/cilium/blob/v1.20.5/pkg/proxy/envoyproxy.go#L49-L63
- https://github.com/cilium/cilium/blob/v1.20.5/pkg/ciliumenvoyconfig/cec_resource_parser.go#L636-L648
- https://github.com/cilium/cilium/blob/v1.20.5/pkg/ciliumenvoyconfig/cec_resource_parser.go#L1058-L1080

The experiment applied the per-CCEC annotation `cec.cilium.io/use-original-source-address: "false"`. The active Envoy listener stopped using the original source address. Packet captures then showed upstream connections sourced from the node's Cilium host address (`10.52.0.8`) and complete request/response handshakes to both receiver Pods.
