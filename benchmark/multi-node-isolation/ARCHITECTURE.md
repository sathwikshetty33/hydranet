# Multi-node architecture findings

- **Source enforcement:** A correlated Hubble `TO_PROXY` event for a fresh cross-node TCP SYN was observed on the source worker. Cilium allocated source-node listener port 15027; the server node independently received port 12483 for the same shared CCEC listener.
- **Shared policy:** Both agents imported the same cluster-wide policy. In the one measured sample, source import skew was 7.641 ms. A successful payload reached the server-node echo receiver through the source-side redirect path.
- **Scope of validation:** This is direct production `Start()`/`Isolate()` helper execution in a two-node k3d cluster on one VM. It does not validate the complete HydraNet DaemonSet, admission webhook distribution, concurrent policy updates, Service VIP semantics, or node-local deception behavior.
- **Integration gap:** `core/envoyconfig` still creates a fixed-address listener; production reconciliation will not accept the address-free CCEC needed for Cilium's dynamic proxy-port allocation.
- **Verdict:** Partial functional evidence for cross-node redirection, with one timed trial and frequent probe timeouts. Do not treat as a multi-node performance or reliability pass.
