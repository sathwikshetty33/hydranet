# HydraNet multi-node Envoy forwarding diagnostics

**Date:** 2026-12-08  
**Cluster:** isolated k3d multi-node cluster, Cilium 1.20.5  
**Evidence:** [`benchmark/envoy-forwarding-diagnostics/20261208T134416Z/`](../envoy-forwarding-diagnostics/20261208T134416Z/)

## Finding

The forwarding failures came from Cilium Envoy preserving the original client Pod source address on its upstream connection. Packet captures show upstream SYNs sourced as the client Pod (`10.52.0.93`) toward receiver Pod IPs. The receiver returned SYN/ACK to that Pod IP; the Pod immediately sent RST because that tuple did not match its original connection to the real backend Service. The TCP handshake therefore never completed and the receiver application did not accept those attempts. This happened for both the same-node receiver (`10.52.0.197`) and the remote receiver (`10.52.1.22`), so remote endpoint selection was not the root cause.

Cilium 1.20.5 defaults `proxy-use-original-source-address` to `true`, and CEC/CCEC metadata defaults `use_original_source_address` to true. Its parser supports the per-resource annotation `cec.cilium.io/use-original-source-address`. The Cilium source comments also describe return-path breakage when original source addresses are used and traffic returns to a different node. See [source references](../envoy-forwarding-diagnostics/20261208T134416Z/SOURCE-REFERENCES.md).

## Evidence

- The production helper invoked actual `Start()` and `Isolate()` for `source-a`. The policy selector acquired `aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa`; the selected Pod's UUID label was not patched. The dynamic listeners were realized on the two Envoy agents (ports 18011 and 19448).
- With the default CCEC, the agent Envoy accumulated `cx_connect_fail` for both endpoints (74 for local, 69 for remote in the captured cumulative stats). Captured SYN/SYN-ACK/RST sequences show the receiver SYN/ACK being routed back to the client Pod address, which reset it. See `agent-envoy-upstream-eds.pcap` and its decoded `.txt` companion.
- After setting the per-CCEC annotation to false, the active listener no longer used the original source address. Two fresh source connections succeeded: one reached the server receiver and one reached the agent receiver. Receiver logs contain each matching payload ID and the source received the receiver response. The follow-up Envoy snapshot showed one successful upstream connection and zero connect failures for each endpoint. See `manual-source-source-preservation-disabled.jsonl`, `receiver-*-source-preservation-disabled.jsonl`, the matching Envoy config/stats, and `agent-envoy-upstream-original-source-disabled.pcap`.
- A second real `Start()`/`Isolate()` invocation added the `bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb` selector member. Its CiliumEndpoint security identity remained **7839 before and after**, with the same identity labels and UUID label. The first Pod's captured CiliumEndpoint had identity **40458** and the same UUID label selected by the policy. Unisolated control traffic from `source-b` continued to reach the real backend while `source-a` was isolated.
- The two production helper calls returned API acknowledgements about 19 ms and 18 ms after their respective T0 timestamps. These are individual API-call observations, not dataplane enforcement latencies; no latency benchmark was run.

## Service locality comparison

With the receiver Service at `internalTrafficPolicy: Cluster`, both Envoy instances had both receiver Pod IPs in EDS. Changing only the experimental Service to `internalTrafficPolicy: Local` did **not** change either EDS assignment. Ordinary ClusterIP traffic did honor the setting: a server-node source selected the server-local receiver after the change.

This matches Cilium 1.20.5 source: its CCEC backend synchronizer calls `SelectBackends(..., nil)`. In that nil-frontend path, Cilium checks `externalTrafficPolicy`; `internalTrafficPolicy` is checked on a frontend path. Kubernetes rejected `externalTrafficPolicy: Local` for this ClusterIP Service. Thus strict node-local CCEC EDS was not achieved with the existing ClusterIP Service and one shared CCEC.

The Service-VIP alternative was also tested in the actual host network namespace: a temporary static Envoy cluster targeting the receiver ClusterIP emitted SYNs from the node address to the ClusterIP but received no response. This alternative is not usable with this cluster's host-network Envoy/socket-LB setup as tested. The temporary CCEC edit was removed with the experiment resources.

## Recommended change

Add this annotation to the shared `hydranet-envoy` CCEC produced by `CiliumEnvoyConfigManager`:

```yaml
metadata:
  annotations:
    cec.cilium.io/use-original-source-address: "false"
```

In `core/isolator/cilium/cilium_envoy_config.go`, the corresponding unstructured-resource change is:

```go
obj.SetAnnotations(map[string]string{
    "cec.cilium.io/use-original-source-address": "false",
})
```

This was validated on the isolated cluster but **not** committed to production code or applied to a production cluster. It preserves the shared CCEC, shared CCNP, dynamic Cilium proxy ports, and EDS service discovery. It does not change Pod labels, security identities, or cluster-wide Cilium identity timers. Receiver-side TCP source addresses become the Cilium host address rather than the originating Pod IP; if Hydranet requires original-source attribution, pass that separately (for example, through an explicitly validated metadata channel). The annotation controls original **source** address handling; original-destination metadata was not exercised in this diagnostic.

## Locality and remaining gaps

The reliability fix worked with both local and remote EDS endpoints, but strict node-local selection remains unresolved for the current shared CCEC and ClusterIP Service. A per-node static endpoint configuration could force locality, but requires node-specific configuration and Pod-IP lifecycle handling, so it would not preserve the current single shared CCEC design. No local-receiver-outage test was run because strict locality was not achieved. The Service-VIP route was unsuccessful as described above.

The continuous source probe was left running longer than intended while collecting evidence: 198 attempts were captured across baseline and isolated periods, including 84 timeouts in that mixed observation window. This exceeded the requested minimal-probe traffic. I stopped the loop; these are not a controlled failure rate and must not be treated as benchmark results. The decisive diagnosis instead comes from packet-level tuple correlation and the two successful post-fix local/remote request-response captures. Hubble CLI was unavailable in the relay container, so the flow evidence is from `cilium-dbg monitor` and targeted packet captures.

## Cleanup and changes

The experimental CCNP was deleted before the CCEC; both test namespaces, test RBAC, Pods, Services, temporary TLS files, and the helper binary were removed. The isolated k3d nodes remain Ready; no experimental CNP/CCEC or test namespace remains. The original Kubernetes cluster was not accessed. No production Go source, identity timer, shared production policy, or production workload was modified. Raw manifests, source snapshots, Envoy/Cilium evidence, and packet captures are preserved in the timestamped evidence directory.
