## Why

`exposeType` cannot select a Kubernetes NodePort Service, so every externally reachable c9s node requires a load balancer controller. On host-level implementations such as k3s ServiceLB, the resulting Service can also claim ports on the cluster hosts themselves.

## What Changes

- Add `NodePort` as a valid `exposeType` on Topology and NodeProfile exposure policy and render it as a Kubernetes NodePort Service without requesting particular node ports.
- Preserve API-server-allocated node ports across ordinary updates and clear the old LoadBalancer address from Node status when the exposure mode changes away from LoadBalancer.
- Document every exposure mode together in the service-exposure guide's Service Types section, including NodePort connection details and the cluster-wide node-port budget.
- Add a NodePort example and update the other exposure-mode enumerations to include it.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `service-exposure`: add the NodePort exposure mode, its rendered Service and status behavior, and the unified documentation requirements.

## Impact

Topology and NodeProfile schemas accept one additional enum value. The node controller renders the selected Service type without changing existing port selection or the default LoadBalancer behavior. Generated CRD and OpenAPI artifacts, tests, examples, and user documentation are updated accordingly.
