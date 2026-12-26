# HydraNet multi-node isolation experiment

**Date:** 2026-12-08 UTC  
**Topology:** k3d on one VM, one K3s server and one K3s agent  
**Versions:** Kubernetes v1.37.2+k3s1, Cilium 1.20.5, Hubble 1.20.5  
**Verdict:** **PARTIAL PASS** for one direct cross-node flow; the requested multi-scenario performance benchmark is incomplete.

## Summary

A separate two-node logical cluster was provisioned without changing the original cluster or its default kubeconfig context. Cilium ran as the CNI with kube-proxy replacement and VXLAN. Both nodes and agents became Ready; DNS, external DNS resolution, and ClusterIP access were restored after enabling `socketLB.hostNamespaceOnly` in this test cluster.

The Cilium CCEC CRDs were initially applied after the agents started. Cilium therefore did not watch the CCEC resources and imported the production CCNP with a `Missing redirect` warning. After restarting only the test cluster's Cilium DaemonSet, both agents watched the CCEC. Cilium dynamically assigned different ports to the same listener on the two nodes: **15027 on the agent/worker** and **12483 on the server**. No port was hardcoded. This restart caused endpoint restoration/regeneration and transient probe failures; those observations are preserved but excluded from the timed sample.

The production `CiliumIsolator.Start()` and `Isolate()` methods were run from benchmark helper Pods. One fresh target Pod on the worker accessed the echo receiver Pod IP on the server. Hubble recorded its first post-T0 SYN at the worker's `TO_PROXY` observation point; the matching source port and payload were accepted and echoed by the server-node receiver. This confirms one cross-node redirection path through the source-node Envoy. The worker receiver Service was configured with endpoints on both nodes. This was not a 20-trial run: concurrent probes in the same sample window had 31 timeouts/errors among 64 attempts after T0, so correctness/reliability is not established.

The complete HydraNet DaemonSet was not deployed. `core/envoyconfig` still emits an explicit listener address (`127.0.0.1` and a fixed port) and validates the complete spec, so its manager is incompatible with the address-free CCEC used here. No production Go code was changed.

## Timed cross-node sample

All durations are relative to T0, the helper's timestamp immediately before the production `Isolate()` call. The actual test was one exploratory sample, not a statistical benchmark.

| Trial | Source node | Destination node | API ack (ms) | Source Cilium import (ms) | Source BPF reload (ms) | First redirection (ms) | Receiver close witness (ms) |
| ---: | --- | --- | ---: | ---: | ---: | ---: | ---: |
| 1 | agent-0 | server-0 | 25.126 | 20.999 | 745.826 | 973.713 | 1004.280 |

The server agent imported the policy at **28.640 ms**; import skew from the source agent was **7.641 ms**. T4 is the source-node Hubble event timestamp at `TO_PROXY` for source port 47670, not an inference from BPF reload. The corresponding receiver accepted the same peer port at 988.577 ms and closed the matching payload at 1004.280 ms. These are downstream receiver witnesses, not exact Envoy listener accept timestamps.

| Measurement | n | Min | Median | P90 | P95 | Max | Mean |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| API acknowledgement | 1 | 25.126 | 25.126 | 25.126 | 25.126 | 25.126 | 25.126 |
| Source policy import | 1 | 20.999 | 20.999 | 20.999 | 20.999 | 20.999 | 20.999 |
| Source endpoint BPF reload | 1 | 745.826 | 745.826 | 745.826 | 745.826 | 745.826 | 745.826 |
| First redirection (T4) | 1 | 973.713 | 973.713 | 973.713 | 973.713 | 973.713 | 973.713 |

Percentiles use Hyndman–Fan type 7; with n=1 every summary statistic equals the observation. These values must not be compared as robust medians or percentiles with the previous n=20 benchmark.

### Comparison to the single-node benchmark

| Metric | Previous single-node n=20 | This cross-node exploratory n=1 |
| --- | ---: | ---: |
| API acknowledgement median | 33.344 ms | 25.126 ms (single observation) |
| Policy import median | 37.165 ms | 20.999 ms at source (single observation) |
| BPF reload median | 757.229 ms | 745.826 ms (single observation) |
| First redirection median | 869.987 ms | 973.713 ms (single observation) |
| First redirection P95 | 1287.546 ms | Not meaningful, n=1 |
| Maximum first redirection | 1555.866 ms | 973.713 ms (single observation) |
| Redirection success rate | 20/20 | At least one correlated redirected/echoed connection; 31/64 post-T0 probe attempts errored or timed out |
| Security identity changes during isolation | 0/21 | Target's identity remained 16331 across policy regeneration; UUID unchanged |

The node count is not the only changed condition. This run used a k3d Docker bridge, VXLAN, different `socketLB.hostNamespaceOnly` configuration, an initial Cilium restart/recovery, and a noisy probe process. It does not establish that node count caused the latency or the observed timeouts.

## Scenario and architecture verdicts

| Area | Verdict | Evidence / limitation |
| --- | --- | --- |
| A: same-node source/destination, 20 trials | **NOT TESTED** | No same-node timed series. |
| B: cross-node direct Pod IP | **PARTIAL PASS** | One target on agent-0 redirected at the source node and reached server-0 receiver; frequent probe timeouts make correctness/reliability incomplete. |
| C: cross-node Service ClusterIP and DNS, 20 trials | **NOT TESTED** | Service routing and DNS were checked during infrastructure preflight only; isolation by Service IP/name was not benchmarked. |
| D: concurrent isolation batches of 2 and 5 | **NOT TESTED** | No concurrent requests were issued. |
| Cilium CCNP across nodes | **PARTIAL PASS** | Both agents imported one shared CCNP; one cross-node flow was redirected. |
| Full HydraNet DaemonSet and admission webhook | **NOT TESTED / integration gap** | Only production methods were invoked by helper Pods. `core/envoyconfig` continues emitting an explicit listener address. |
| Pod UUID and security identity during the timed policy update | **PASS for sampled target** | UUID stayed `5dc4…2aad`; Cilium security identity stayed 16331 before and after Isolate/BPF reload. |
| Control Pod and DNS/external traffic under isolation | **NOT TESTED** | No control workload or policy-specific DNS/external probe was run. |
| Established connections | **NOT TESTED** | The source used fresh connections; no connection was kept open across isolation. |

Architecture questions: one shared CCNP was observed importing on both nodes; source-side redirection was observed on the worker, and the worker's Envoy listener port was 15027. The matching backend receiver was on the server, so this sample's post-Envoy path crossed nodes. Whether any HydraNet instance can isolate a remote Pod follows from the cluster-scoped API and production Isolate implementation, but this run invoked the helper on the target's node and did not verify remote-node invocation. Node-local deception handling is not established. The current evidence cannot determine added cross-node isolation latency from a comparable 20-trial control. Concurrent updates, established-connection behavior, Service VIP preservation, and UDP behavior remain unverified.

## Resource and reproducibility notes

The cluster is a logical two-node topology on one 2-vCPU, 7.7-GiB VM, not independent machines or failure domains. Cilium used VXLAN and kube-proxy replacement. The test Helm values, create/delete scripts, Cilium CRDs, CCEC/receiver source, and raw node/pod/agent snapshots are retained here. At final capture the host had about 3.0 GiB memory available and 1.8 GiB disk free (94% filesystem use). No VM resources or original-cluster settings were changed.

The original kubeconfig context remains untouched. All cluster operations used `benchmark/multi-node-isolation/cluster.kubeconfig`. The Cilium agents needed a restart only because CRDs were added after their initial startup in this manually created cluster; the reproducible `create-cluster.sh` installs those CRDs before Cilium.

## Cleanup and retained cluster

Removed the temporary `hydranet-isolation` CCNP, benchmark namespace and Pods, benchmark RBAC, test receiver namespace and Deployment, and shared test CCEC. Verified that no benchmark redirect policy remains. The separate k3d cluster is retained for later development, with Cilium, Hubble, CoreDNS, and the CEC CRDs installed. The original single-node cluster and its shared CCEC/policies were not touched.

Raw evidence and exact timestamps are under `raw/`; the one timed record is in `trials.csv` and `trial-measurements.json`. The 20-trial same-node, cross-node, Service, and concurrent benchmarks remain outstanding.
