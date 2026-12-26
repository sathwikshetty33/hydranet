# Isolated TCP redirect diagnosis

Apply `namespace-workloads.yaml`, then `policy-single-8080.yaml`. The policy deliberately has one TCP port, no L3 selector, and no other egress rule. It selects only the test source Pod using the Hydranet identity label and references the existing shared CCEC. Do not apply any DNS exception or port range for this first test.

The application receiver responds `APP-DIRECT:<payload>`. The shared CCEC's existing test echo backend returns `<payload>`. These distinguish direct delivery from delivery through Envoy.
