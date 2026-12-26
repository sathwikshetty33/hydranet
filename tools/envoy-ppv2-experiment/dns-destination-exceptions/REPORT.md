# Cilium DNS destination exceptions vs Envoy redirects

**Run date:** 2026-12-05 (UTC)  
**Cluster:** `hydranet-vm`, Kubernetes `v1.37.2+k3s1`  
**Cilium:** `quay.io/cilium/cilium:v1.20.5`  
**Envoy:** `quay.io/cilium/cilium-envoy:v1.39.6-1794557904-dee711ff0e84b106edd0abcdd71961af1b870359`

## Verdict

The CoreDNS direct exception is technically expressible and behaved as intended in the isolated tests: valid DNS replies arrived over both UDP/53 and TCP/53 from the kube-dns Service and the CoreDNS Pod IP. The experiment did **not** demonstrate a successful Hydranet redirect for the app test traffic. In the destination-specific policy variant with a broad direct `cluster` allow, application marker responses came directly from the app Pod. In the selector-only variants, application TCP timed out; Cilium's BPF policy map showed no application allow or proxy-port entry, and the shared listener counters remained at zero. Therefore none of the tested configurations passes the full acceptance criteria.

This is not evidence that Cilium 1.20.5 rejects a `toEndpoints` DNS exception. It is evidence that the exact policy/listener setup tested here did not prove the complete desired routing behavior. Do not deploy this composition based on API validation alone.

## Environment inspection

- There were no pre-existing CNP or CCNP resources at experiment start.
- Cilium's `kube-proxy-replacement` was enabled.
- `kube-dns` was `10.43.0.10`, exposing TCP/UDP 53. Its only ready EndpointSlice address was `10.42.0.71`.
- The CoreDNS Pod labels were `k8s-app=kube-dns`; its Cilium identity labels included `k8s:io.kubernetes.pod.namespace=kube-system` and `k8s:k8s-app=kube-dns`.
- No NodeLocal DNSCache DaemonSet or Pod was present.
- Existing shared CCEC `hydranet-envoy`, UID `1b4ffa47-252d-4a63-ade0-97aa399bdbe2`, resourceVersion `67349`, generation `1`, was read and left unchanged. It contained listener `hydranet-redirect` at `127.0.0.1:11304` and a TCP proxy cluster pointing to the existing test echo receiver at `hydranet-envoy-test/hydranet-test-receiver:8080`.
- The test namespace's source endpoint had its unique `hydranet.io/pod-id=dns-experiment-client` label at Pod creation. No labels were changed during the experiment.

## Test resources and policy variants

Saved workload manifests are in [namespace-workloads.yaml](namespace-workloads.yaml). They created a source Pod, a test app Pod listening on TCP 53/8080/5432 with `APP:<port>:` response markers, and a ConfigMap-mounted probe. The test client sent a valid DNS A query for `kubernetes.default.svc.cluster.local`, both to `10.43.0.10:53` and `10.42.0.71:53`, and opaque TCP payloads to the app Service and Pod IPs.

All policies selected only the isolated client using namespace, app, and `hydranet.io/pod-id` labels.

### A. Broad cluster TCP listener redirect plus separate DNS exception

Applied `hydranet-dns-experiment-a` from [policy-a.yaml](policy-a.yaml), with `toEntities: [cluster]`, TCP `1-65535` and the existing CCEC listener; a separate `toEndpoints` rule allowed CoreDNS TCP/UDP 53 without a listener; `toEntities: [world]` preserved the intended external egress rule.

The policy condition was `Valid=True`. UDP DNS and TCP DNS both returned valid DNS messages from the CoreDNS Service and direct Pod IP. The three app TCP probes timed out rather than returning an app marker or an Envoy echo. During the A run, Envoy's `hydranet_redirect` downstream connection count and receiver-cluster upstream connection count were zero. The receiver log had no marked payload from the experiment client. External TCP timed out in this run.

The DNS exception therefore passed the observed DNS-path portion; A did not demonstrate cluster redirect or external egress.

### B. Broad direct cluster allow plus destination-specific redirect

Applied `hydranet-dns-experiment-b` from [policy-b.yaml](policy-b.yaml). It included `toEntities: [cluster]`, `toEntities: [world]`, and a listener redirect to the app Pod selector on TCP 53/8080/5432. During iteration, the app redirect was tried first with range `1-65535`, then wildcard port `0`, then explicit ports; each policy update was accepted.

With the broad direct cluster allow in place, app TCP returned `APP:53:...`, `APP:8080:...`, and `APP:5432:...` from the real app Pod. DNS TCP/UDP returned valid DNS responses. External TCP connected to `1.1.1.1:443` (the probe then sent an intentionally invalid TLS prefix, and the peer closed without application data). This variant did not redirect the selected app traffic to Envoy. It demonstrates that the tested broad allow composition cannot be relied on to preserve the destination-specific redirect.

### C. `NotIn` selector for non-kube-system Pod destinations

Applied `hydranet-dns-experiment-c` from [policy-c.yaml](policy-c.yaml): a TCP listener rule selected destinations whose `k8s:io.kubernetes.pod.namespace` was `NotIn [kube-system]`; a separate CoreDNS rule allowed TCP/UDP 53; `world` was allowed. The API condition was `Valid=True`.

CoreDNS TCP/UDP succeeded. App TCP to both the Service IP and direct Pod IP timed out. The live BPF map had CoreDNS identity entries for 53/TCP and 53/UDP with `PROXY PORT NONE`; it had no app identity entry and no proxy-port entry. This did not establish a usable negative-selector redirect. This is a datapath result for this exact rule and cluster, not proof that Cilium's API schema lacks Kubernetes `NotIn` expressions.

### D. Positive app endpoint selector control

Applied `hydranet-dns-experiment-d` from [policy-d.yaml](policy-d.yaml), replacing the `NotIn` selector with exact `namespace=hydranet-dns-experiment, app=dns-experiment-app` labels and listing the three tested TCP ports. The API accepted the policy, CoreDNS remained directly reachable, but application TCP still timed out. The BPF policy map again showed only the CoreDNS 53/TCP and 53/UDP allows, without an app-specific allow or proxy mapping. Envoy's custom listener downstream counter and its receiver-cluster upstream connection counter remained zero.

The positive control confirms that this run did not validate a working `toEndpoints` listener redirect to the existing CCEC listener. It also means the negative selector result alone cannot explain the redirect failure.

## Observed traffic matrix

| Destination / traffic | Baseline (no test policy) | A: cluster redirect + DNS allow | B: cluster allow + app redirect | C/D: endpoint selectors |
|---|---|---|---|---|
| CoreDNS endpoint UDP/53 | Valid DNS answer | Valid DNS answer | Valid DNS answer | Valid DNS answer |
| CoreDNS endpoint TCP/53 | Valid DNS answer | Valid DNS answer | Valid DNS answer | Valid DNS answer |
| App TCP/53 | `APP:53` marker | Timeout | `APP:53` marker (direct) | Timeout |
| App TCP/8080 | `APP:8080` marker | Timeout | `APP:8080` marker (direct) | Timeout |
| App TCP/5432 | `APP:5432` marker | Timeout | `APP:5432` marker (direct) | Timeout |
| External TCP/443 | Timeout on baseline attempt | Timeout in A attempt | TCP connected in B | TCP connected in later policy probes |
| Shared Envoy listener | No experiment traffic | No downstream/upstream counter increase | No downstream/upstream counter increase | No downstream/upstream counter increase |

The baseline external attempt and A external attempt timed out, while later policy attempts connected. External-path behavior was therefore inconsistent during this short run; external preservation should be retested in a stable environment before acceptance.

## Cilium policy and source findings

- The Cilium 1.20.5 policy documentation describes endpoint selectors and `toEndpoints` matching by endpoint labels, and says L4 policy is applied after Service port mapping. A `toPorts.listener` field references a named listener in a CEC/CCEC and redirects matching traffic to Envoy: [Cilium 1.20.5 Kubernetes policy constructs](https://docs.cilium.io/en/stable/security/policy/kubernetes/), [Layer 4 policy](https://docs.cilium.io/en/stable/security/policy/layer4/).
- Cilium's 1.20.5 source implements policy-map lookup using precedence. The BPF source explicitly gives proxy redirects precedence over non-proxy allows when the competing entries have the same precedence, then compares LPM specificity. See [`bpf/lib/policy.h` at v1.20.5](https://github.com/cilium/cilium/blob/v1.20.5/bpf/lib/policy.h#L1648-L1750).
- Endpoint regeneration adds proxy redirects before syncing the policy map, and removes stale redirects after the new map is installed: [`pkg/endpoint/policy.go` at v1.20.5](https://github.com/cilium/cilium/blob/v1.20.5/pkg/endpoint/policy.go#L2607-L2654).
- The v1.20.5 endpoint proxy-ID helper comments that port ranges identify a proxy by the range's first port and overlapping proxy port ranges are unsupported: [`pkg/endpoint/policy.go` at v1.20.5](https://github.com/cilium/cilium/blob/v1.20.5/pkg/endpoint/policy.go#L2297-L2359). This makes the broad `1-65535` listener rule especially important to revalidate; policy API acceptance does not prove that every port in a range receives the intended redirect.
- Selector composition: `toEntities` and `toEndpoints` are separate L3 alternatives in separate egress rules here. There is no tested single-rule AND-NOT across an entity and endpoint selector. A negative `toEndpoints` expression was accepted, but the live test did not show an app datapath entry.
- `toServices` was not separately tested. Service traffic was exercised via `kube-dns` and the app Service, alongside direct Pod-IP tests. No conclusion is made here about every `toServices`/DNAT combination.

## Acceptance criteria

1. TCP/53 to designated DNS endpoint bypasses Envoy: **Observed pass** in all policy variants; valid DNS response, no listener counter activity.
2. UDP/53 to designated DNS endpoint bypasses Envoy: **Observed pass** in all variants; valid DNS response.
3. TCP/53 to ordinary endpoint is redirected: **Fail / not demonstrated**; B went direct to the app, A/C/D did not produce a successful Envoy response.
4. TCP/8080 and TCP/5432 ordinary endpoint redirects: **Fail / not demonstrated**, same observed behavior.
5. External TCP remains functional: **Inconclusive**; baseline and A timed out, later B/C/D connected.
6. No unrelated workload or existing policy modified: **Pass**. Only the experiment namespace and uniquely named CCNPs were created; CCEC and production resources were read-only.

## Observability and limitations

Hubble was enabled in the Cilium agent (`cilium-dbg status` showed `Hubble: Ok`, with a 4095/4095 flow buffer), but the retained flow ring had rolled past the experiment client flows by the time I queried it after cleanup. I therefore do not claim a Hubble verdict record for these trials. The experiment used `cilium-dbg endpoint get`, `cilium-dbg bpf policy get`, `cilium-dbg envoy admin listeners/metrics`, CoreDNS wire responses, app marker responses, and the existing echo receiver logs. The custom Envoy listener was loaded (`/hydranet-envoy/hydranet-redirect::127.0.0.1:11304`) but its downstream count remained zero in the redirect trials. Consequently, original-destination metadata at that listener was unavailable.

No production Cilium policy, CCEC, Cilium configuration, identity timer, agent, or node was changed. All test CCNPs and the namespace were deleted. Verification returned NotFound for the experiment namespace and test CCNP names. The existing CCEC UID, resourceVersion, and generation remained `1b4ffa47-252d-4a63-ade0-97aa399bdbe2`, `67349`, and `1`.

## Recommendation

Keep the DNS exception as an isolated candidate: a `toEndpoints` CoreDNS label selector with TCP/UDP 53 and no listener is supported by the policy model and produced valid direct DNS responses. Do not yet use either the broad entity redirect or the selector-based alternative as a production recommendation. The tested shared listener path did not receive redirected traffic, while a broad direct `cluster` allow resulted in direct app responses. Before deployment, resolve why these validated policies do not install an application proxy mapping, then repeat with explicit destination ports and verify a nonzero Envoy listener counter plus the expected marker at its upstream. The broad `1-65535` range needs independent treatment given the v1.20.5 source behavior noted above.
