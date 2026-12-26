# Shared Cilium Envoy CCEC test

This test deploys the shared cluster-scoped `hydranet-envoy` CCEC and a
test-only echo receiver. It does not create or change any Cilium policy and
does not run `CiliumIsolator.Start()` or `Isolate()`.

The manager lives in `core/envoyconfig`. It creates the CCEC only if absent,
reuses it only when the full desired `spec` matches, and refuses to update a
different existing resource. The receiver is deliberately not labeled with
`hydranet.io/pod-id`.

## Apply and inspect

```sh
kubectl apply -f tools/envoy-ppv2-experiment/shared-ccec/receiver.yaml
kubectl rollout status deployment/hydranet-tcp-echo -n hydranet-envoy-test
go run ./tools/envoy-ppv2-experiment/shared-ccec/ensure --print
go run ./tools/envoy-ppv2-experiment/shared-ccec/ensure
kubectl get ccec hydranet-envoy -o yaml
kubectl exec -n kube-system cilium-k7nzv -- cilium-dbg envoy admin listeners
kubectl exec -n kube-system cilium-k7nzv -- cilium-dbg envoy admin clusters
```

The listener omits `address` so Cilium allocates a TPROXY port for policy
redirects. Envoy binds that dynamically allocated port on loopback and uses a
TCP proxy to the EDS cluster named
`hydranet-envoy-test:hydranet-test-receiver:8080`. CCEC `backendServices` asks
Cilium to populate EDS from the test Service's ready endpoints. No HTTP filter
or PROXY protocol is configured. The current `core/envoyconfig` Go manager still
emits the old explicit address and will reject this live spec as different; do
not use the `ensure` command to reconcile this manifest until that separate
implementation is intentionally updated.

The test client can exercise the receiver directly with a local
`kubectl port-forward`:

```sh
kubectl port-forward --address 127.0.0.1 -n hydranet-envoy-test \
  svc/hydranet-test-receiver 18080:8080
python3 tools/envoy-ppv2-experiment/shared-ccec/client_test.py \
  --host 127.0.0.1 --port 18080 --connections 16
```

This verifies the echo receiver, not the Cilium Envoy path. A direct local
connection to Cilium Envoy's redirect listener is not equivalent to a Cilium
policy redirect because the Cilium BPF metadata listener filter expects
redirect metadata. The direct listener attempt reset; this test therefore does
not claim Envoy-to-receiver payload forwarding. Testing that path requires the
next approved policy validation stage.

## Test receiver contract

The production repository currently contains protocol handlers but no
production receiver listener or Service. The HTTP handler uses
`fasthttp.ServeConn` with an empty request callback; it expects HTTP bytes and
does not consume `StreamSession` source/destination metadata. The deployed test
receiver is a concurrent raw TCP echo server used only to test transport
behavior and must not be presented as the deception engine.
