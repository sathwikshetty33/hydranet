# HydraNet multi-node isolation performance benchmark

**Run:** 2026-12-08 UTC  
**Environment:** isolated two-node k3d cluster  
**Production revision:** `5007764`  
**Trials:** 145 production `CiliumIsolator.Start()` / `Isolate()` invocations

## Executive summary

The production isolator completed all **145/145** isolation calls. Each of the 145 target Pods retained its UUID label and Cilium security identity, and every target UUID was present in the final shared CCNP selector. The final selector contained **179 unique values** (145 formal targets plus retained values from earlier setup/pilot Pods) with no duplicate values. Cilium 1.20.5 was unchanged; its identity grace period and jitter remained at 5 s and 30 s.

Sequential same-node and cross-node trials redirected 20/20 fresh connections each, with median monitor-observed T4 of **894.611 ms** and **955.588 ms**. All 40 had matching receiver acceptance and successful source responses. The four Service cases redirected and returned traffic in 20/20 trials. Remote-node invocation completed 10/10 trials.

Concurrency evidence is mixed. Two-target batches completed all calls and receiver delivery, but the T0 skew was large (median 1.839 s) and the corresponding Cilium monitor events were absent from the retained streams, so T4 is N/M. Five-target batches completed 50/50 calls and receiver acceptance, and the monitor contained 50 correlated redirect events. However, its host-receipt timestamps lagged receiver acceptance in 37/50 trials (median T4 minus T6: 11.144 s). Those T4 values are delayed observation upper bounds and **must not be read as true effective-redirection latency**. Only 31/50 targets had at least ten successful post-redirect source responses in the recorded probe window.

**Overall verdict: PARTIAL PASS.** The production policy path works across nodes, Services, and remote invocation without identity changes. Sequential performance is close to the historical single-node T4 median. High-concurrency latency cannot be accepted as a true dataplane distribution until Cilium event capture is timestamped at source or otherwise shown not to buffer; BPF reload and Envoy listener acceptance were not directly measured.

## Environment and topology

| Component | Version / topology |
| --- | --- |
| Kubernetes | v1.37.2+k3s1 |
| Cilium / Hubble | 1.20.5 |
| Cilium Envoy image | `quay.io/cilium/cilium-envoy:v1.39.6-1794557904-dee711ff0e84b106edd0abcdd71961af1b870359` |
| HydraNet | revision `5007764`; production Go source not modified |
| Nodes | `k3d-hydranet-mn-server-0` (172.29.0.3), `k3d-hydranet-mn-agent-0` (172.29.0.4) |
| Host | 8 vCPU, 8.27 GB RAM; k3d cluster retained after cleanup |
| Identity timers | `IdentityChangeGracePeriod=5e9 ns`; `CiliumIdentityMaxJitter=3e10 ns`; unchanged |

The experiment used the dedicated kubeconfig and lightweight benchmark Pods, not a full HydraNet DaemonSet. The harness invokes the actual production `Start()` and `Isolate()` methods. A persistent shared CCNP was updated through `Isolate()`; it was never patched as a substitute. Controlled TCP receivers and legitimate backends were deployed on both nodes. Receiver placement was not optimized.

## Measurement method and limits

All latencies are milliseconds from T0 immediately before the production `Isolate()` call. T1 is successful return from the method. T2 is the earliest attributable agent policy-import event where per-row evidence exists. T4 is correlated to source endpoint/IP and TCP source port where available, otherwise to source IP within the Pod IP lifetime. The monitor stream contains no usable kernel event timestamp; its `_host_received` timestamp is when the benchmark host read the event. It is a close witness in sequential runs, but buffering under five-target load makes it an upper bound there.

| Timestamp | Result |
| --- | --- |
| T0 | Captured per trial |
| T1 (Isolate/API acknowledgement) | 145/145; summary below |
| T2 (policy import) | Agent imports observed; concurrent shared-policy events are not uniquely attributable to individual targets |
| T3 (endpoint BPF reload completion) | **N/M**; endpoint policy-build IDs were recorded, but no reload completion timestamp was available |
| T4 (first monitor redirect event received by host) | Available for 125 trials; N/M for D. Five-target T4 is a delayed upper bound under event buffering |
| T5 (Envoy listener acceptance) | **N/M**; no per-connection Envoy acceptance timestamp was exposed |
| T6 (receiver acceptance) | Receiver application logs correlated to trial payload IDs; separate from Envoy acceptance |
| T7 (successful source response) | Measured for 125 trials; not available for established-connection trials, and available in 35/50 five-target trials |

Percentiles use Hyndman–Fan type 7 interpolation. `aggregate-statistics.json` includes min, median, P90, P95, max, mean, standard deviation, sample counts and success counts for each scenario. Full 145-row measurements and source evidence are linked below.

## Per-scenario results

The table reports API/T1 median, T2 median, T4 sample count and median/P95, T6 receiver-accept median, and T7 sample count/median. T4 for E is explicitly the delayed monitor-observation time, not a valid effective-latency estimate. Full min/median/P90/P95/max/mean distributions are in the aggregate JSON.

| Scenario | n | Isolate success | API median | T2 median | T4 n / median / P95 | T6 median | T7 n / median | Verdict |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| A. Same node | 20 | 20/20 | 94.479 | 100.621 | 20 / 894.611 / 1185.891 | 919.110 | 20 / 921.058 | PASS |
| B. Cross node, direct Pod IP | 20 | 20/20 | 93.889 | 83.838 | 20 / 955.588 / 1927.778 | 972.109 | 20 / 985.096 | PASS |
| C. ClusterIP, distributed endpoints | 5 | 5/5 | 89.556 | 66.143 | 5 / 794.090 / 1110.137 | 797.811 | 5 / 802.621 | PASS |
| C. ClusterIP, remote endpoints | 5 | 5/5 | 103.059 | 55.251 | 5 / 1031.024 / 1452.962 | 1051.030 | 5 / 1067.119 | PASS |
| C. DNS, distributed endpoints | 5 | 5/5 | 122.354 | 97.485 | 5 / 1446.738 / 4990.680 | 1477.446 | 5 / 1490.472 | PASS |
| C. DNS, remote endpoints | 5 | 5/5 | 153.261 | 153.526 | 5 / 1647.225 / 4319.946 | 1673.109 | 5 / 1679.714 | PASS |
| D. Two concurrent targets | 20 | 20/20 | 135.172 | 114.897 | 0 / N/M / N/M | 1087.398 | 20 / 1093.396 | PARTIAL |
| E. Five concurrent targets | 50 | 50/50 | 1267.490 | 307.458 | 50 / 36899.947* / 62896.733* | 20314.436 | 35 / 8387.851 | PARTIAL |
| F. Established TCP connection | 5 | 5/5 | 110.166 | 123.736 | 5 / 1412.982 / 1786.306 | 1422.071 | 0 / N/M | PARTIAL |
| G. Remote-node invocation | 10 | 10/10 | 115.436 | 113.910 | 10 / 1288.706 / 1486.684 | 1303.438 | 10 / 1310.377 | PASS |

`*` E T4 values are host monitor receipt times and are delayed upper bounds; they are not accepted as the effective-redirection latency distribution. D’s receiver and source-response evidence confirms redirected traffic, but T4 cannot be reconstructed without substituting another event.

The complete sequential and remote trial table (source node, intended destination, per-trial values, receiver node, identity checks and result) is in [`validated-trials.csv`](../multi-node-isolation/20261208T144300Z/validated-trials.csv). It includes all 145 trials; N/M is preserved where a timestamp was not observed.

## Concurrency and policy propagation

### Two targets

Ten batches covered 20 target invocations, with one target on each node per batch. All calls succeeded, all target UUIDs appeared in the final selector, there were no duplicate selector entries, and receiver logs confirmed 20/20 delivery with 20/20 source responses. Batch T0 skew had a median of **1.839 s** and maximum **3.243 s**, so the synchronization barrier did not produce tightly simultaneous starts. All-target `Isolate()` completion from the first T0 was a median **2.049 s**; all-target receiver acceptance was a median **3.505 s**. The stored monitor streams do not contain matching target events; T4 is N/M rather than inferred from T6.

### Five targets

Ten batches covered 50 targets distributed across both nodes. Persistent warm helper Pods removed container startup from the call path. T0 skew was median **92.400 ms**, maximum **447.665 ms**. All 50 `Isolate()` calls succeeded, all 50 UUIDs were present in the final policy selector, no selector values were duplicated, and receiver logs accepted all 50 trial IDs. All-target `Isolate()` completion from the first T0 was a median **2.471 s**; all-target receiver acceptance was a median **48.092 s**. In 15/50 trials no source HYDRANET response was observed in the bounded probe window; 31/50 trials recorded at least ten successful redirected source responses. The monitor contains 50 candidate to-proxy events, but receiver T6 preceded the host-received monitor T4 in 37/50 trials. Therefore, the apparent 36.900 s median T4 is capture delay, not a defensible measurement of actual redirection latency.

Both nodes imported shared-policy updates. Across the 140 rows with imports on both agents, the absolute difference between each row’s earliest server and worker import timestamp had a 6.694 ms median and 578.498 ms maximum. This is an observed import-log skew, not a per-endpoint BPF completion measurement. No `Isolate()` failures, lost UUID selector updates, or duplicate selector entries were found. API resource-version conflict and retry counters were not instrumented, so their absence from the result log does not prove that no internal retry occurred. The recorded wall-clock sample does not establish a precise node-to-node clock offset; concurrent timestamps should be interpreted with the measured T0 skew and monitor buffering caveats.

## Forwarding, identity and connectivity

- **Identity and labels:** 145/145 target Cilium security identities and UUID labels were unchanged. No target restart was recorded. The final CCNP snapshot contains all 145 formal target UUIDs exactly once; it has 179 unique values overall, including earlier pilot targets that were deleted. Selector cleanup is not automatic, so list growth is linear unless the policy is pruned.
- **Controls:** Both control Pods continued receiving `REAL:control` responses during the run. The retained logs contain 1,465 server and 1,464 worker successful control observations (2,929 total).
- **DNS and external traffic:** Four representative isolated Pods retained internal DNS over UDP and TCP, external DNS resolution, and external TCP connectivity. Internal non-DNS UDP probes timed out in all four observations; this benchmark does not demonstrate UDP isolation or redirection.
- **TCP forwarding:** Same-node, cross-node, Service and remote-invocation trials had successful receiver payload deliveries. In E, all target payloads were accepted by a receiver even though only 35 source responses were observed during the probe window. No unexpected legitimate-backend response was recorded after each target’s successful redirection in the sequential sample. E’s delayed monitoring means the transition boundary is not precise there.
- **Established flows:** All five already-open TCP connections reset after isolation (approximately 0.8–1.7 s after T0 in the raw records). Fresh connections were redirected to the receiver, but the benchmark process did not record a successful source response for those F trials; report this separately from T4/T6.
- **Receiver locality:** Actual receiver placement is recorded per row. Across the 145 trials, receiver accepted connections on the server 74 times and worker 71 times. This records observed placement only; the shared ROUND_ROBIN/EDS config was left unchanged and locality is not guaranteed.

## Resource utilization

The host provided 8 vCPU and 8.27 GB RAM. Baseline node samples were 135m CPU / 888 MiB on the worker and 202m / 1,372 MiB on the server. During five-target concurrency they were 141m / 885 MiB and 200m / 1,371 MiB. At those snapshots Cilium agents used 44–64m CPU and 485–518 MiB each; Cilium Envoy used 4–5m CPU and 18–19 MiB each. The controlled receiver Pods used 0–2m CPU and about 6 MiB each. The harness used transient production-method helper Pods (10m/16Mi requests, 100m/64Mi limits); no persistent HydraNet DaemonSet was deployed, and short-lived helper peak CPU/memory was not separately profiled. These are lightweight point samples, not continuous per-container profiling. The host had about 2.8 GiB available memory at final capture. Disk usage was 87% at the pre-run snapshot and 89% after the run (3.54 GB free); the change cannot be attributed solely to this experiment. No extra infrastructure or VM resources were provisioned. Cilium, Envoy and operator restart counters matched the earlier baseline snapshots; all system Pods were Running/Ready after cleanup. No OOM event counter was collected. Per-phase `kubectl top`, host snapshots and resource sampler output are preserved under the run’s `raw/` directory.

## Historical comparison

Historical single-node production-method benchmark (20 trials): API median **33.344 ms**, T2 median **37.165 ms**, BPF reload median **757.229 ms**, T4 median **869.987 ms** / P95 **1287.546 ms**. Current same-node medians were API **94.479 ms**, T2 **100.621 ms**, T4 **894.611 ms** / P95 **1185.891 ms**. The same-node T4 median is 24.624 ms (2.8%) higher; its P95 is 101.655 ms (7.9%) lower. API and policy-import medians are higher in this run. These are separate clusters and resource/network conditions, so the difference cannot be attributed to node count. Current T3 is N/M, so no current BPF-reload comparison is available.

The prior identity-transition benchmarks were 24.765 s median with default identity timers and 0.816 s with zero jitter/grace. This run did not modify those settings or change endpoint identities; the sequential path achieved a sub-second median T4 without identity transitions. The five-target monitor delay prevents a comparable concurrency conclusion.

## Verdict by acceptance criteria

| Criterion | Verdict | Evidence |
| --- | --- | --- |
| Same-node and cross-node fresh TCP isolation | PASS | 40/40 monitor correlations, receiver accepts and source responses |
| Service-based interception | PASS | 20/20 across ClusterIP/DNS and local/remote endpoint mixes |
| Remote invocation placement independence | PASS | 10/10, enforcement evidence on target nodes |
| Two-target concurrency | PARTIAL PASS | Calls and receiver deliveries pass; poor T0 skew and T4 monitor gap |
| Five-target concurrency | PARTIAL PASS | Calls/selectors/receiver accepts pass; T4 observation buffered; 15 responses missed in bounded probe window |
| Established TCP behaviour | PARTIAL PASS | Existing flows reset; fresh redirect reached receiver but no source-response witness |
| UUID/security identity preservation | PASS | 145/145 unchanged; no target restarts |
| Control connectivity, DNS and external TCP | PASS | 2,929 control records; four target checks for DNS/external paths |
| Internal non-DNS UDP behavior | NOT TESTED for isolation | Four probe timeouts; no UDP redirection claim |
| BPF reload and Envoy acceptance timing | NOT MEASURED | T3/T5 are N/M, not inferred |
| No identity timer change | PASS | Cilium config snapshots retain original settings |

## Cleanup and retained evidence

Removed the benchmark-owned `hydranet-isolation` CCNP before removing its `hydranet-envoy` CCEC, then deleted the `hydranet-mn-perf` and `hydranet-envoy-test` namespaces and their temporary RBAC. Temporary webhook TLS files and Python bytecode were removed. The dedicated k3d cluster was retained as requested; both nodes are Ready, Cilium reports healthy, and no benchmark Pods, namespaces, policies, CCEC, ClusterRole or ClusterRoleBinding remain. No production source, original single-node cluster, shared production policy, identity timer or VM allocation was changed.

The timestamped run directory [`20261208T144300Z`](../multi-node-isolation/20261208T144300Z/) preserves raw evidence, manifests, final pre-cleanup policy/endpoint snapshots, resource captures, 145-row source measurements, validated measurements, aggregate JSON and the benchmark harness. The final CCEC/CCNP snapshots describe the experiment immediately before cleanup and are evidence only; those resources are no longer installed.

### Key artifacts

- [`validated-trials.csv`](../multi-node-isolation/20261208T144300Z/validated-trials.csv) — all 145 normalized trial rows
- [`validated-results.json`](../multi-node-isolation/20261208T144300Z/validated-results.json) — detailed normalized records
- [`aggregate-statistics.json`](../multi-node-isolation/20261208T144300Z/aggregate-statistics.json) — scenario distributions and method notes
- [`trial-measurements.json`](../multi-node-isolation/20261208T144300Z/trial-measurements.json) — original harness measurements
- [`run_benchmark.py`](../multi-node-isolation/20261208T144300Z/run_benchmark.py), [`live/start-isolator.go`](../multi-node-isolation/live/start-isolator.go), and [`postprocess.py`](../multi-node-isolation/20261208T144300Z/postprocess.py) — benchmark driver, production-method helper source and normalization source
- [`raw/`](../multi-node-isolation/20261208T144300Z/raw/) and [`manifests/`](../multi-node-isolation/20261208T144300Z/manifests/) — source logs, monitor streams and YAML snapshots
