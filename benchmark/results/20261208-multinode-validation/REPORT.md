# HydraNet multi-node validation — 2026-12-08

## Executive summary

**Overall verdict: PARTIAL PASS for policy selection and identity stability; FAIL for reliable end-to-end Envoy redirection in this run.** The experiment proves that the production `Start()` / `Isolate()` path can update the shared CCNP selector for one pre-labelled Pod on the agent node when invoked from the server node. The Pod's UUID label and Cilium security identity did not change during isolation, and Cilium imported the policy and reloaded the target endpoint. Cilium monitor showed traffic redirected to the node-local dynamic Envoy proxy port.

The full acceptance run did not pass. Two attempted target runs did not have captured pre-isolation probe baselines. After policy update, the probe failed frequently (28/54 and 36/71 fresh probes timed out); only one run produced a hash-correlated payload at the receiver, after 49.8 seconds, and the second produced none. Envoy reported upstream connection failures. I stopped rather than launch 20 timed trials or concurrency batches against an unstable path. No aggregate latency distribution is claimed.

The core distinction is clear: selector updates avoid an identity transition, but they still cause policy import and endpoint BPF regeneration. Those policy stages were observed in under 0.8 seconds. They do not by themselves prove successful forwarding through the configured CCEC to the receiver.

## Environment and cleanup

- Reused the existing isolated k3d cluster and its dedicated kubeconfig. Kubernetes was K3s `v1.37.2+k3s1`; Cilium / Hubble components were `1.20.5`; two nodes were Ready.
- Cilium, Cilium Envoy, operator, CoreDNS, Hubble Relay and the baseline test receiver were healthy before the timed attempt. Same-node Pod IP, cross-node Pod IP, receiver ClusterIP, cluster DNS, external DNS and external TCP each passed five sequential checks (25/25).
- Host CPU count: 2. Host memory: 7.7 GiB. Disk before cleanup: 2.9 GiB free / 90%; after cleanup: 4.4 GiB free / 85% (about 1.5 GiB reclaimed); after experiment cleanup: 3.4 GiB free / 89%. No VM resources were changed.
- Removed two completed no-mount experiment containers, specifically identified obsolete benchmark image tags/layers, temporary helper binaries, and later the old benchmark helper copies from both k3d nodes. Preserved the cluster, kubeconfig, source, and historical report/raw artifacts.
- The k3d cluster remains Ready. The experiment CCNP, CCEC, namespaces, test receiver, real-backend Service, test RBAC, TLS Secret, and generated helper binaries were removed. The dynamic Hydranet listener disappeared after its CCEC was removed. No experiment resources remain.
- The original `default` context remains selected and its single node is Ready. Its Cilium resources were the same before/after (the existing `hydranet-envoy` CCEC); no experiment objects were applied there.

Inventory is in `preflight-time.txt`, `docker-*-before.txt`, `docker-*-after.txt`, `disk-*.txt`, `memory-*.txt`, `default-*-before.txt`, `default-*-after.txt`, and `*-after-cleanup.txt` files in this run directory.

## Implementation and deployment validation

- `go test ./...` and `go vet ./...` passed. Packages compile; the repository packages reported no unit test files. The helper was built and executed. No production Go implementation was changed during this run.
- The existing address-free CCEC was installed in the isolated cluster by the benchmark setup manifest. Production `Start()` then successfully validated/reused that resource. This run therefore verifies CCEC reuse/validation, not CCEC creation by the production manager.
- Cilium allocated per-node listener/proxy ports dynamically: agent `18011`, server `19448`. The CCEC listener had no explicit address. No proxy port was hardcoded.
- The CCEC did not expose the `status.conditions[Valid]` condition expected by `setup-dataplane.sh`; that script timed out waiting for it even though the agents installed the listener. Agent Envoy listener output and Cilium proxy-port trace were used as evidence instead.
- The complete HydraNet DaemonSet was not deployed. The production ServiceAccount role in `k8s/hydranet-webhook/00-namespace-rbac.yaml` lacks CCEC `get` and `create`; the isolated-cluster `auth can-i` checks returned `no`. The k3d cluster also lacked cert-manager and a Tetragon workload/socket. A test-only ClusterRole and temporary TLS Secret were used for the helper fallback.
- The helper invoked the real production `Start()` and `Isolate()` methods remotely (caller on server, target on agent). Its `NODENAME` was deliberately set to a nonexistent test node so `Start()`'s existing-Pod reconciliation would not label unrelated test/system Pods. Targets had unique `hydranet.io/pod-id` labels at Pod creation. Thus the production existing-Pod labeller and full DaemonSet lifecycle were not validated.

## Policy and identity evidence

The production isolator created one shared `hydranet-isolation` CCNP, then updated its `hydranet.io/pod-id` selector in place. The selector contained the target IDs; `Isolate()` did not patch Pod labels. The Cilium agent logs show policy import followed by endpoint BPF reload. For the two targets, numeric Cilium identities were respectively `14153` and `11520`; the identity-change log occurred at initial endpoint creation only. No identity-change event followed either `Isolate()` update, and the UUID labels remained the values assigned at Pod creation.

A control Pod on the server node retained its reserved, non-selected ID; two captured probes returned successfully and their hashes did not appear in receiver logs. Baseline connectivity checks also passed. This is a limited control check, not proof of broad workload connectivity under concurrent isolation.

Cilium monitor output from trial 2 explicitly showed the target endpoint's packet redirected to proxy port `18011`. This confirms the policy selector and kernel-to-Envoy redirect path. It does not prove that the configured CCEC listener forwarded every connection to Hydranet. Envoy cluster metrics showed upstream `cx_connect_fail` counters (96 for receiver endpoint `10.52.0.142`, 39 for `10.52.1.106` in the captured cumulative snapshot). Hash correlation found one target payload in the receiver logs in trial 1 and none in trial 2.

## Trial observations

Only two attempts were made; both lack captured pre-isolation baseline probe records and neither is a valid benchmark trial. The exact event data is in `trial-summary.csv`, `trial-00*-isolate.jsonl`, the per-trial probe logs, Cilium agent logs, monitor logs, receiver logs, policy snapshots and endpoint snapshots.

| Trial | Source → caller node | API ack (ms) | Cilium import (ms) | BPF reload (ms) | First observed redirect to proxy (ms) | Envoy arrival | First correlated receiver payload | Probe result |
| --- | --- | ---: | ---: | ---: | ---: | --- | ---: | --- |
| 1 | agent → server | 17.969 | 21.498 | 499.299 | Not captured | Not instrumented | 49,799 ms after T0 | 26 echoes, 28 timeouts; payload eventually confirmed |
| 2 | agent → server | 15.610 | 18.935 | 788.201 | 5,737 ms after T0 (first observed event) | Not instrumented | None observed | 35 echoes, 36 timeouts; no receiver hash match |

`T0` is the helper's timestamp immediately before `Isolate()`; `T1` is returned immediately after the production API patch call. Cilium import and BPF reload times come from timestamped agent logs. Trial 2's monitor was started before target creation and recorded the first matching `to-proxy` event, but its probe did not establish a captured pre-isolation baseline. Do not interpret that 5.737-second observation as a clean enforcement-latency measurement. Trial 1's monitor began too late to capture T4. Envoy has no per-connection arrival timestamp in the evidence collected, so T5 is marked uninstrumented; receiver hash matches are reported separately and not substituted for T5.

### Historical comparison

| Stage | Previous single-node median / P95 | This run observations |
| --- | --- | --- |
| API acknowledgement | 33.344 / 50.928 ms | 15.610–17.969 ms, n=2, invalid baseline |
| Cilium policy import | 37.165 / 63.869 ms | 18.935–21.498 ms, n=2, invalid baseline |
| Endpoint BPF reload | 757.229 / 1129.781 ms | 499.299–788.201 ms, n=2, invalid baseline |
| First effective redirection | 869.987 / 1287.546 ms | No valid distribution; one first-observed proxy event at 5,737 ms, one unrecorded |

The previous single-node run had 20/20 successful correlated redirections and 178 successful control probes. These multi-node observations are not statistically comparable: the sample is invalid/incomplete, and the cluster topology and resource conditions differ. No min/median/P90/P95/mean is reported for the current run.

## Scenario verdicts

| Scenario | Verdict | Evidence / limitation |
| --- | --- | --- |
| Same-node isolation | NOT TESTED | No same-node target/caller benchmark was run. |
| Cross-node isolation, agent target called from server | PARTIAL PASS | Production method updated the selector; monitor observed proxy redirection; receiver forwarding was unreliable. |
| Reverse cross-node direction | NOT TESTED | No server target called from agent. |
| Service/DNS selection | PARTIAL PASS | Baseline service and DNS worked. Target probes used a real-backend Service DNS name; no stable end-to-end CCEC receiver path was established. |
| Concurrent batches of 2 and 5 | NOT TESTED | Stopped because serial redirect reliability failed. |
| Remote-node `Isolate()` call | PARTIAL PASS | Actual production method ran remotely and patched the CCNP. This was a helper Pod, not a DaemonSet agent. |
| Unaffected control connectivity | PARTIAL PASS | Control Pod returned two captured echo responses; baseline checks passed. Sample too small to claim reliability. |
| Established TCP connection behavior | NOT TESTED | Target probe deliberately opened fresh TCP connections; no persistent connection was held across isolation. |
| Add/remove isolation lifecycle | PARTIAL / NOT TESTED | Add was exercised. Current production API has no per-Pod unisolate operation; rapid toggles and safe independent removal were not testable without manually patching the policy. |
| Pod deletion/recreation or IP change | NOT TESTED | No lifecycle churn trial was run. |
| UUID and Cilium security identity stability | PASS for tested updates | UUID values unchanged; numeric identities stable across `Isolate()`; no cluster identity timer was changed. |
| Full DaemonSet, webhook and existing-Pod reconciliation | NOT TESTED | RBAC/telemetry/certificate blockers; fallback helper intentionally bypassed existing-Pod reconciliation. |

## Operational/scalability implications

The implementation uses one shared CCNP and one shared CCEC; it does not create one policy resource per isolated Pod. The shared CCNP's identity selector grows by one UUID value per isolation. Therefore resource count stays approximately constant while selector size, patch payload size, policy recalculation, and concurrent update contention grow with the isolated set. The code uses optimistic locking/retry and a per-process update mutex, but this run did not load-test 100, 1,000, or 10,000 targets or quantify operator/API/agent CPU and memory. No safe scale threshold is claimed. The delete/recreate path also needs explicit stale selector cleanup; the current isolator has no per-target removal method.

Cilium documents listener redirects as supported through a CEC/CCEC reference in a policy, with raw Envoy configuration and only minimal validation; endpoint policy changes can trigger endpoint regeneration independently of identity changes. See [Cilium 1.20.5 Layer 4 policy redirects](https://docs.cilium.io/en/stable/security/policy/layer4/) and [Endpoint Lifecycle](https://docs.cilium.io/en/stable/security/policy/lifecycle/).

## Final verdict and next steps

Dynamically selecting one already-labelled Pod through the existing shared CCNP is technically supported and **does not require changing that Pod's security identity during `Isolate()`**. This avoids identity-transition delay and does not require cluster-wide identity timer changes. The test confirms policy import, endpoint regeneration, and a kernel redirect to the dynamically allocated Envoy port.

However, **this run does not validate a production-ready multi-node Hydranet redirect**: the full DaemonSet could not start with the current production RBAC, the receiver path was intermittent, and two incomplete attempts cannot replace the requested 20-trial benchmark. The approach is not preferable to the existing persistent label-selected policy until the CCEC/Envoy upstream connection failures are resolved and the full DaemonSet is validated. The structural difference is that the shared policy's selector can be updated without a Pod identity change; the Cilium policy-regeneration stage still remains.

Recommended follow-up: add CCEC `get/create` permissions to the production RBAC only after review; validate CCEC creation from an empty state; diagnose the Envoy upstream `cx_connect_fail` path with a working receiver and correlated monitor/Hubble evidence; then repeat a stable, warmed-baseline 20-trial run on each direction before concurrency/lifecycle tests. Add a safe per-Pod removal/garbage-collection path before testing rapid add/remove transitions.
