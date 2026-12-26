# Effective Cilium to Envoy redirection latency benchmark

**Date:** 2026-12-08 UTC  
**Cluster:** Kubernetes v1.37.2+k3s1, Cilium 1.20.5, single node (`hydranet-vm`)  
**Trials:** 20 production `CiliumIsolator.Start()` / `Isolate()` trials  
**Primary result:** first Cilium-observed redirect (T4 − T0), median **869.987 ms**

## Result

After removing the explicit address from the shared `hydranet-envoy` listener, Cilium dynamically allocated proxy port `15856`. The production isolator's existing CCEC/listener reference then worked without Go implementation changes. All 20 calls to `Isolate()` succeeded, all 20 targets produced a correlated Hubble `TO_PROXY`/`FORWARDED` SYN event, and the shared Envoy receiver's exact probe payloads confirmed the Envoy path in all 20 trials.

The primary latency is **T4 − T0**, where T4 is the first matching source flow observed by Hubble as redirected toward Envoy. This is an observed effective dataplane result; it is not inferred from the BPF reload time. T5 is reported separately: payload-level receiver confirmation exists for 20/20 trials, but a receiver-side timestamp could be correlated in only 18/20 because two concurrent receiver log records were interleaved. Those 18 timestamp measurements use the receiver's `closed` event for the exact probe payload, so they are a later witness/upper bound for arrival through Envoy, not the exact Envoy listener accept time.

## Per-trial measurements

All durations are milliseconds relative to each trial's T0. `—` means no exact receiver event timestamp was recoverable; it does not mean the payload failed to arrive. `trials.csv`, `trial-measurements.json`, and raw event files contain source timestamps and correlations.

| Trial | Isolate/API ack (ms) | Cilium import (ms) | BPF reload (ms) | First redirection (ms) | Envoy arrival witness (ms) |
| ----- | --------------------: | -----------------: | --------------: | ---------------------: | -------------------------: |
| 1 | 12.693 | 16.092 | 790.111 | 1150.744 | 1753.334 |
| 2 | 45.701 | 65.472 | 980.304 | 1010.438 | — |
| 3 | 16.478 | 21.536 | 625.792 | 667.437 | 1121.096 |
| 4 | 35.043 | 40.497 | 1017.098 | 1233.816 | 1724.215 |
| 5 | 23.273 | 26.450 | 506.280 | 764.838 | 1161.932 |
| 6 | 36.284 | 45.531 | 724.346 | 900.233 | 1272.583 |
| 7 | 50.940 | 58.444 | 816.795 | 930.557 | 1410.623 |
| 8 | 50.927 | 61.357 | 959.217 | 988.598 | 1295.836 |
| 9 | 19.970 | 29.349 | 1044.152 | 1087.950 | — |
| 10 | 41.582 | 56.808 | 1453.218 | 1555.866 | 1784.668 |
| 11 | 38.030 | 46.423 | 1112.758 | 1273.424 | 1324.190 |
| 12 | 31.644 | 33.833 | 471.133 | 534.443 | 638.681 |
| 13 | 49.971 | 63.785 | 710.891 | 789.850 | 814.523 |
| 14 | 25.316 | 26.931 | 973.864 | 1025.230 | 1048.524 |
| 15 | 40.712 | 43.851 | 828.286 | 839.741 | 861.833 |
| 16 | 14.044 | 18.139 | 472.454 | 625.690 | 646.396 |
| 17 | 23.743 | 27.136 | 483.224 | 721.525 | 742.157 |
| 18 | 48.658 | 47.053 | 467.251 | 632.586 | 686.477 |
| 19 | 23.126 | 29.793 | 492.220 | 736.940 | 761.177 |
| 20 | 17.587 | 23.475 | 472.984 | 644.989 | 665.914 |

## Aggregate statistics

Percentiles use linear interpolation, Hyndman–Fan type 7. T5 statistics use the 18 exact receiver timestamps only.

| Measurement | n | Min (ms) | Median (ms) | P90 (ms) | P95 (ms) | Max (ms) | Mean (ms) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Isolate/API acknowledgement | 20 | 12.693 | 33.344 | 50.067 | 50.928 | 50.940 | 32.286 |
| Cilium policy import | 20 | 16.092 | 37.165 | 61.600 | 63.869 | 65.472 | 39.098 |
| Endpoint BPF reload | 20 | 467.251 | 757.229 | 1051.013 | 1129.781 | 1453.218 | 770.119 |
| First redirection (T4) | 20 | 534.443 | **869.987** | 1237.777 | 1287.546 | 1555.866 | 905.745 |
| Receiver confirmation timestamp (T5 witness) | 18 | 638.681 | 1084.810 | 1732.951 | 1758.034 | 1784.668 | 1095.231 |

## Procedure and evidence

The shared CCEC was backed up before modification. In the repository manifest `tools/envoy-ppv2-experiment/shared-ccec/ccec.json` and the live CCEC, only the listener's explicit `address` field was removed. CCEC name `hydranet-envoy`, listener name `hydranet-redirect`, filter chain, upstream cluster, backend service and unrelated fields were preserved. Cilium 1.20.5 did not realize the change in place; the authorized CCEC was recreated under the same name to make Cilium parse and allocate its listener port. Its UID consequently changed. No port is hardcoded in the CCEC. The live listener was `127.0.0.1:15856`, and Cilium's proxy-port registry mapped `/hydranet-envoy/hydranet-redirect` to `15856`.

The harness in `benchmark/effective-redirection/` invokes the production `Start()` and `Isolate()` methods. Twenty target Pods and one control Pod were created in an isolated namespace. Each had a UUID identity label before its endpoint was created. Clients opened fresh TCP connections continuously; before each isolation call the driver waited for a fresh baseline probe, invoked `Isolate()`, and continued probing until the first correlated Hubble redirect. The control client continued probing throughout. T0 and T1 came from the harness; T2 and T3 came from Cilium agent logs; T4 came from the Hubble source flow timestamp correlated by source port and probe UUID. No BPF timestamp was substituted for T4.

Validation found:

- All 20 `Isolate()` calls and policy updates succeeded; the resulting CCNP was `Valid=True`.
- All 20 target UUIDs were in the selector; the control UUID was absent. The policy used an `In` expression with the 20 target UUIDs plus a nonmatching sentinel.
- All 20 target endpoints had egress policy enabled; the control endpoint remained egress-disabled by this policy.
- All 21 UUID labels and all 21 Cilium security identity IDs were unchanged between before/after snapshots.
- The control's 178 in-run probes all reached the real backend; all 1,971 in-run probes across targets and control returned successful echoes. Probe errors: zero.
- Hubble showed the per-target redirected SYNs to proxy port `15856`. Envoy receiver logs matched the unique payload hashes in all 20 trials. Shared Envoy receiver cluster counters increased from 6,127 to 6,221 connections/requests during the run.

Raw evidence includes `isolate-events.jsonl`, `hubble.jsonl`, `cilium-agent.log`, receiver logs, before/after endpoint and Pod snapshots, policy snapshots, Envoy cluster/listener snapshots, `trial-correlations.json`, and `validation.json`. The CCEC backups and final live CCEC capture are also in this directory. The earlier 50 ms probe attempt overloaded the receiver and was discarded before any isolation calls; it is retained as `overloaded-50ms-*` evidence. The accepted run used a configured 250 ms probe interval (actual interval median 380.414 ms, P90 447.059 ms), which limits temporal resolution. Cluster metrics API was unavailable. No VM resource allocation was changed.

## Comparison to previous measurements

The prior 20-call production-method benchmark measured API acknowledgement median 14.71 ms, policy import median 18.74 ms, and endpoint BPF reload median 315.76 ms, but it had no effective redirects because the shared listener did not have a Cilium-allocated proxy port. In this run those medians were 33.344 ms, 37.165 ms, and 757.229 ms respectively, under concurrent probe load and the same single-node cluster conditions. The valid new dataplane metric is T4 median 869.987 ms; the previous run had no T4 samples, so there is no direct prior production-path T4 comparison.

Previously measured identity-transition medians were 24.765 s with default identity timers and 0.816 s with zero jitter/grace. This experiment did not change those timers or endpoint identities. Its T4 result reflects policy update, endpoint policy realization, and first observed fresh-packet redirection together; it is not an identity-transition measurement. It establishes that the policy-based path avoids an identity transition, not a like-for-like speed comparison with the prior timer experiment.

## Limitations and integration gap

T4 is the first matching Hubble event, so actual enforcement can have become effective before the next probe was observed. The configured 250 ms interval and observed scheduling variation bound measurement precision. Exact Envoy listener accept timestamps were not collected; the separate T5 values are receiver close timestamps for matching payloads, and two trials lack these timestamps due to receiver log interleaving. The receiver was the test TCP echo service, not a deception engine.

The production Go implementation was not modified. `core/envoyconfig` still emits the explicit listener address and compares the entire CCEC spec; its manager will reject the corrected live CCEC. The CLI/reconciliation path therefore needs a separate implementation update before it can own this corrected configuration. The benchmark exercised the existing `CiliumIsolator.Start()` and `Isolate()` path directly.

## Cleanup and retained state

Deleted the temporary `hydranet-isolation` CCNP and `hydranet-effective-redirect` namespace, including all 21 Pods and the benchmark ConfigMap. Confirmed no benchmark Pods or CiliumEndpoints remain and Cilium reports **0 redirects active**. The shared CCEC remains installed with the corrected address-free listener and dynamically assigned port mapping; the test receiver deployment is an existing shared test fixture and was not removed. The temporary local TLS files created for `Start()` were removed.

The live CCEC was recreated because the installed Cilium did not refresh the listener/proxy mapping after an in-place spec update. Its current UID is recorded in `ccec-retained-final.yaml`. Identity timers, endpoint labels, existing shared policies and production workloads were not changed.
