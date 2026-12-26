# Effective Cilium to Envoy redirection: preflight result

> Superseded for end-to-end production-path validation by the [20-trial benchmark](../20261208-effective-redirection-latency/REPORT.md), run after the authorized shared CCEC address correction. This report remains the historical record of the earlier preflight and its constraints.

**Date:** 2026-12-08 UTC  
**Cluster:** Kubernetes v1.37.2+k3s1, Cilium 1.20.5, single node (`hydranet-vm`)  
**Scope:** Diagnose the failed Envoy delivery from the existing `CiliumIsolator` benchmark and validate the listener-address hypothesis in an isolated test.  
**Production-path 20-trial benchmark:** Not run. The existing production isolator cannot target the temporary test CCEC without a code or shared-resource change, both prohibited by the task constraints.

## Finding

The explicit listener address on the shared CCEC explains why the earlier production-path benchmark did not reach Envoy in this cluster. Cilium 1.20.5's installed parser invokes `AllocateCRDProxyPort(listenerName)` only when `listener.GetAddress() == nil` (`pkg/ciliumenvoyconfig/cec_resource_parser.go:475-490`). The live shared CCEC `hydranet-envoy` specifies `127.0.0.1:11304`; before the isolated test its listener was loaded in Envoy, but the Cilium proxy-port state had no entry for it and Cilium reported zero active redirects.

The production isolator hardcodes the policy's listener reference to `CiliumClusterwideEnvoyConfig/hydranet-envoy`, listener `hydranet-redirect` (`core/isolator/cilium_isolator.go:30-31, 165-170`). It has no configuration field to select another CCEC. Therefore a temporary no-address CCEC can prove the datapath works, but cannot enable a valid production `Start()`/`Isolate()` benchmark while the shared object remains unchanged.

## Isolated datapath validation

A temporary namespace, source Pod, no-address CCEC and one test CCNP were created from the existing manifests under `tools/envoy-ppv2-experiment/no-address-validation/`. The source Pod had IP `10.42.0.77`, Cilium endpoint `1874`, security identity `46111`, and label `hydranet.io/pod-id=redirect-no-address-client`. The backend receiver was `10.42.0.167:8080` through Service `10.43.209.119:8080`.

- Before the test CCNP was applied, a fresh TCP connection to the receiver returned the exact `baseline-check` payload.
- With the test CCNP applied, the endpoint's realized egress rule selected the listener `/hydranet-envoy-no-address-test/hydranet-redirect-no-address-test`, allocated proxy port `19085`, and left security identity `46111` unchanged.
- Cilium monitor recorded the correlated TCP SYN `10.42.0.77:54674 -> 10.42.0.167:8080` with `action redirect`, followed by `-> proxy port 19085`.
- Envoy's isolated upstream cluster counters showed `cx_total=2` and `rq_total=2` in the first saved snapshot, then `3` for each after another captured probe. The shared CCEC's upstream cluster counters remained at zero in both snapshots. The probe payload was echoed back by the receiver.

These observations establish a successful Cilium-to-Envoy redirect with the no-address listener configuration. The response payload itself is not the proof; the Cilium redirect trace and Envoy upstream connection/request counters are.

## Timing results and limits

This preflight did not time `Isolate()` or run the requested 20 production trials. The successful test rule was applied directly from a temporary manifest, and its connection was sent after the rule was active. It cannot provide T0–T5 values or effective redirection latency from the production method.

The preceding production-method benchmark remains the only valid sample for `Isolate()` and policy regeneration: 20/20 calls succeeded; median method/API acknowledgement was 14.71 ms, policy import 18.74 ms, and endpoint BPF reload 315.76 ms. It recorded no Envoy redirect and therefore has no valid T4 or T5 measurements. BPF reload is not substituted for redirection latency. See [`20261208T.isolate-policy-latency.md`](../20261208T.isolate-policy-latency.md).

## Verdicts

1. **Policy update success:** Demonstrated in the prior 20-trial production benchmark (20/20).
2. **Endpoint policy enforcement:** Demonstrated in the prior benchmark (20/20 selected targets, no endpoint identity changes).
3. **Identity transition avoidance:** Demonstrated; policy selection and regeneration occurred without changing endpoint identities.
4. **Effective dataplane redirection:** Demonstrated in the isolated no-address CCEC test. Not demonstrated through production `Isolate()` against the unchanged shared CCEC.
5. **Confirmed Envoy arrival:** Demonstrated in the isolated test through Envoy upstream counters. No confirmed Envoy arrival exists for the production-path benchmark.
6. **Effective redirection latency from `Isolate()`:** Not measured. No aggregate or trial values are reported because the required production-path redirect was unavailable under the constraints.

## Evidence files

- `cilium-monitor.txt`: source endpoint policy verdict and redirect-to-proxy trace with event timestamp.
- `endpoint.json`: realized endpoint policy, security identity, and allocated proxy port.
- `envoy-listeners.txt`, `envoy-clusters.txt`, `envoy-clusters-after.txt`: Envoy listener and upstream counter evidence.
- `proxy-ports.txt` and `proxy-ports-after-cleanup.txt`: Cilium proxy-port state during the test and after delayed release.
- `probe-output.txt`: payload returned by the correlated probe.
- `test-policy.yaml`: temporary test CCNP as applied.
- `cilium-1.20.5-parser-excerpt.txt` and `cilium-proxy-port-release-excerpt.txt`: relevant installed-version source excerpts.
- `shared-ccec-before.yaml`: unchanged shared CCEC captured before the test.
- Existing manifests in `tools/envoy-ppv2-experiment/no-address-validation/` reproduce the temporary configuration.

Monitor timestamps are Cilium agent event timestamps in UTC with nanosecond display precision; application and receiver are on the same cluster node, but no synchronized application-side T0 was recorded for this one-off datapath proof. Accordingly, no latency is inferred from these timestamps.

## Cleanup

Deleted the temporary test CCNP, CCEC, Pod and namespace. Verified the namespace and API objects are absent and that the shared `hydranet-envoy` CCEC still has UID `1b4ffa47-252d-4a63-ade0-97aa399bdbe2`, resourceVersion `67349`, generation `1`. The existing `hydranet-isolation` CCNP was absent before and after. No production Pods, labels, identity timers, or shared CCEC fields were changed.

After CCEC deletion, Envoy no longer lists the temporary listener and Cilium reports zero active redirects. The temporary allocated port remained in the agent state during Cilium's five-minute port reuse delay, then disappeared. `proxy-ports.txt` records the allocation during the test and `proxy-ports-after-cleanup.txt` records the final state. This matches the installed Cilium 1.20.5 source; no manual edit was made to Cilium-managed state.
