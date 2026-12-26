# Cilium Envoy forwarding configuration validation

**Date:** 2026-12-08  
**Scope:** Isolated k3d multi-node cluster, Cilium 1.20.5  
**Result:** Pass

## Configuration under validation

The current working-tree version of `core/isolator/cilium/cilium_envoy_config.go` adds the annotation `cec.cilium.io/use-original-source-address: "false"` to the desired Cilium Envoy configuration and checks that annotation when validating an existing configuration. The production implementation was built as-is for this validation; no repository production code was changed by the test.

## Results

- Two source Pods initially reached the real backend.
- Production `Start()` and `Isolate()` isolated source A. The generated CCNP was valid, and its UUID selector matched source A alone.
- The CCEC carried the requested annotation. Cilium realized the shared `hydranet-redirect` listener on both nodes and dynamically assigned proxy ports (18011 and 19448); no port was hardcoded. The active listener metadata represented `use_original_source_address=false`.
- Four fresh TCP connections from source A reached the receiver and returned responses: two to the local receiver and two to the remote receiver. Envoy reported zero upstream connection failures.
- Source B continued to reach the real backend during source A's isolation.
- Source Pod UIDs, labels, UUID labels, Cilium endpoint IDs, and security identity IDs were unchanged across the test.
- A second production `Start()` against the existing CCEC succeeded, validating the existing-resource annotation check. Its API acknowledgement followed immediately; this was a correctness check, not a latency benchmark.

This validates the source-address annotation as a working fix for the observed multi-node Envoy forwarding failure in this isolated setup. Receiver application behavior beyond the successful echo response was outside scope.

## Cleanup and limits

The test CCNP, CCEC, namespaces, ClusterRole, ClusterRoleBinding, TLS files, and helper binary were removed. Both cluster nodes are Ready; the test namespaces are absent and no CNP/CCNP/CCEC resources remain. The temporary node-side helper was removed with `sudo docker exec` after the unprivileged Docker socket attempt was denied.

Evidence and raw command outputs are in [`20261208T142308Z`](../envoy-forwarding-diagnostics/20261208T142308Z/), including the production method timestamps, generated CCEC/CCNP, pre/post endpoint snapshots, redirected and control responses, Envoy admin/log evidence, and post-cleanup state. This is a focused functional validation, not a repeated-trial latency benchmark or production-cluster test.
