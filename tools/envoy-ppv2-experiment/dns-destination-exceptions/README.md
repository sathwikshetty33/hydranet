# DNS destination exception experiment

This directory contains the isolated manifests and repeatable probe used to validate Cilium 1.20.5 policy/redirect composition. The experiment reuses the already-existing `hydranet-envoy` CiliumClusterwideEnvoyConfig and its test echo backend. It does not change that resource.

Apply the namespace and workloads with `kubectl apply -f namespace-workloads.yaml`. Policies are deliberately separate files and should be applied one at a time. Delete only the uniquely named `hydranet-dns-experiment-*` policies plus this namespace during cleanup.

The probe is mounted in the source Pod as `/probe/probe.py`; it sends valid DNS questions over TCP and UDP and marked opaque payloads to the app service and Pod IPs, plus a TCP connection to `1.1.1.1:443`.
