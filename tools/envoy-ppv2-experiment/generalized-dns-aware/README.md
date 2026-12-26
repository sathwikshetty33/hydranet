# Generalized DNS-aware egress experiment

This directory contains the isolated Kubernetes resources used for the 2026-12-05 Cilium 1.20.5 validation. The complete results and caveats are in [`benchmark/results/20261205T.cilium-generalized-dns-aware-egress.md`](../../../benchmark/results/20261205T.cilium-generalized-dns-aware-egress.md).

## Files

- `resources.yaml`: namespace, temporary source and receiver Pods, DNS responder, ordinary backend, and test client/server code.
- `ccec.yaml`: separate no-address CiliumClusterwideEnvoyConfig. It does not edit the shared Hydranet CCEC.
- `candidate-a.yaml`: one clusterwide policy combines wildcard cluster TCP redirect, approved CoreDNS DNS rules, and world egress.
- `candidate-b-general.yaml` + `candidate-b-dns.yaml`: same behavior split across two policies.
- `source-b.yaml` + `candidate-b-only.yaml`: second endpoint fixture and selector used to verify independent isolation and deletion.
- `candidate-c-dns5353.yaml`: nonstandard-port DNS proxy test for UDP/TCP 5353.
- `results/policy-create-trials.csv`: 20 policy-create and endpoint-update observations.
- `results/policy-create-trials.json`: raw trial records.
- `results/measure-policy-create.py`: timing harness used for the trials.

Apply in order: `resources.yaml`, `ccec.yaml`, and one candidate policy set. The test namespace and every experiment policy and CCEC have been deleted from the cluster. The YAML is retained as a reproducible experiment fixture.

## Cleanup

```sh
kubectl delete ccnp hydranet-generalized-dns-a hydranet-generalized-dns-b-general hydranet-generalized-dns-b-dns hydranet-generalized-dns-c-dns5353 --ignore-not-found
kubectl delete ciliumclusterwideenvoyconfig hydranet-generalized-dns-test --ignore-not-found
kubectl delete namespace hydranet-generalized-dns-test --ignore-not-found
```
