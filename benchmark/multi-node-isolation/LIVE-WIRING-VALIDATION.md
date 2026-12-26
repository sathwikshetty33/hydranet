# Live Cilium Envoy config wiring validation

**Date:** 2026-12-08 UTC

## Verdict

**PARTIAL / integration blocked.** The new CCEC manager's desired spec matches the existing CCEC on the default live cluster, and Cilium has realized its address-free listener. The actual `CiliumIsolator.Start()`/`Isolate()` path could not be exercised safely end-to-end.

## What was checked

- `go test ./core/isolator/cilium ./core/config ./cmd` passed compilation; these packages contain no test files.
- Using the default kubeconfig, `CiliumEnvoyConfigManager.Ensure()` was run with receiver `hydranet-envoy-test/hydranet-test-receiver:8080`. It returned successfully after comparing the existing live CCEC with the desired spec. This was read-only because that CCEC already existed and matched.
- The live Cilium 1.20.5 agent reported the realized listener `/hydranet-envoy/hydranet-redirect::127.0.0.1:14655`; port 14655 was dynamically allocated.
- The deployed `hydranet-agent` ServiceAccount cannot `get` or `create` `ciliumclusterwideenvoyconfigs.cilium.io`. The current ClusterRole grants CCNP permissions only, so `Start()` will fail at CCEC `Get` when running under that ServiceAccount.
- The live test receiver Service currently has no ready endpoints. Even after fixing RBAC, Envoy has no healthy receiver endpoint for a successful forwarded-response test.

## Why Start/Isolate was not run

The original single-node cluster is the default live context. `Start()` calls `LabelExistingPods()` on the local node and would assign UUID labels to every unlabeled Pod there, so running it would mutate unrelated live workloads. I instead attempted the production methods in the retained isolated k3d cluster.

Before the test Pods could start, the k3d agent was already reporting `DiskPressure` (93% image filesystem use) and kubelet evicted both test Pods. The production methods therefore did not execute. Temporary receiver, namespace, RBAC, and TLS resources created for the attempt were removed. No production resources or default-cluster policies were changed.

The isolated cluster was stopped while disk pressure was present; its containers and state were retained. Restart the preserved cluster with:

```sh
sudo docker start k3d-hydranet-mn-serverlb k3d-hydranet-mn-server-0 k3d-hydranet-mn-agent-0
```

Use `benchmark/multi-node-isolation/cluster.kubeconfig` for that cluster.

## Remaining requirements for an end-to-end pass

1. Grant the HydraNet ServiceAccount `get` and `create` on `ciliumclusterwideenvoyconfigs.cilium.io` (and preserve existing CCNP permissions).
2. Restore a healthy receiver endpoint behind `hydranet-test-receiver:8080` in an isolated test cluster.
3. Run `Start()` and `Isolate()` in that isolated cluster, confirm CCEC `Valid=True`, inspect dynamic listener allocation, and correlate a new redirected flow with receiver evidence.
