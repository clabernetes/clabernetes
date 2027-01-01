---
title: Node profiles
description: Reusable direct-workload Kubernetes policy referenced explicitly by network Nodes.
icon: Settings2
---

A `NodeProfile` contains reusable Kubernetes policy for the direct device workload that
realizes one or more Nodes. It keeps Kubernetes deployment concerns separate from the
containerlab-shaped Node payload.

Typical profile settings include:

- CPU and memory for a Node's primary application container
- scheduling, tolerations, and affinity rules
- service exposure
- Kubernetes image pull policy and pull Secrets
- status probes
- persistence
- a network-isolation request for device-side interfaces
- management overlay address allocation

Device privilege, capabilities, and devices are never profile policy: they come from the imported
containerlab package's plan.

## Explicit references

A Node references at most one NodeProfile in the same namespace:

```yaml
apiVersion: c9s.run/v1alpha1
kind: NodeProfile
metadata:
  name: lab-policy
spec:
  resources:
    requests:
      memory: 4Gi
      cpu: "2"
  statusProbes:
    enabled: true
---
apiVersion: c9s.run/v1alpha1
kind: Node
metadata:
  name: srl1
spec:
  profileRef:
    name: lab-policy
  kind: nokia_srlinux
  image: ghcr.io/nokia/srlinux:26.3
```

Profiles are not selected by labels and are not merged into inheritance chains. Fields set on the
referenced profile take precedence over supported global `Config` defaults; omitted fields use
their built-in defaults or, where available, Config resolution. `spec.resources` is one whole
field-level selection: its quantities are not deep-merged with kind/image/generic resource blocks,
and `resources: {}` explicitly suppresses those global blocks. Service exposure uses the built-in
`LoadBalancer` default because Config has no exposure-mode field. Set `spec.expose.exposeType` to
`ClusterIP`, `Headless`, `NodePort`, or `None` to override it. See
[Service Types](/docs/guides/expose-configuration#service-types) for each mode.

`spec.deployment.networkIsolation` runs the device's data-plane interfaces in a private network
namespace. `true` isolates the device-side interfaces while the connectivity sidecar keeps
Kubernetes transport, the management router/mesh, and Link transport legs in the Pod namespace;
`false` keeps the shared Pod network namespace. The device container must be privileged or carry
`CAP_SYS_ADMIN`, because the launch boundary enters the private namespace before executing the
image process. The runtime creates the namespace in a dedicated init container, moves the
device-side management and Link legs into it, and leaves the sidecar in the Pod namespace. An
omitted value leaves the field unset, so behaviour depends on the Node kind: kinds in the
`keysight_ixia-c` family resolve to `true` at profile resolution because their entrypoint claims
every interface it can see, and all other kinds behave as `false`. Set `false` explicitly on an
ixia-c Node to opt out. For a Topology, configure the equivalent field at
`spec.deployment.networkIsolation`; the Topology controller copies an explicit value into the
generated NodeProfile and leaves it unset otherwise. Same-Pod and loopback Links are not yet
supported inside an isolated device namespace. Network sysctls declared by the imported
package apply inside the private device namespace, so they configure the device's network stack
instead of the Pod's; the sidecar's own hardening of the Pod namespace is unaffected.

The `spec.scheduling.affinity` field accepts the native Kubernetes node affinity, pod affinity, and
pod anti-affinity structure. A single NodeProfile can be referenced by multiple Nodes, so the
same affinity policy can be reused across direct device Pods. For a Topology, configure the
equivalent field at `spec.deployment.scheduling.affinity`; the Topology controller copies it into
the generated NodeProfile.

c9s considers a Node ready only when every device application container representing it is running
and passes its Kubernetes probes: readiness behavior declared by the imported containerlab plan,
and any image-defined OCI healthcheck or Node `healthcheck` contract merged over it, translate
into container startup and readiness probes. When `statusProbes.enabled` is true, optional TCP or
SSH probe configuration adds an application-level requirement executed inside the device
container; c9s does not infer ports, credentials, or behavior from a containerlab kind or image
name.

For a kind whose imported plan declares no readiness behavior and an image without a healthcheck,
this generic signal is intentionally process-level: a running network OS may still be booting
services or converging protocols. Declare a `healthcheck`, define one in the image, or configure
an explicit TCP or SSH probe when application-level readiness is required.

SSH probe credentials are stored in a Secret that c9s creates for the Node; the probe workload
reads the password from that Secret. The planner finishes its input and plan before resolving probe
credentials. If the same bytes already appear in the declared topology or generated plan, such as
the Cumulus VX default password included by containerlab, c9s does not treat that coincidence as
a leaked probe password. Other Secret values remain screened from plan artifacts. A refused plan
is reported on the Node as `PlanApplied=False` with reason `PlanRejected` and a Warning event; the
last applied workload keeps running.

If a Node names a profile that does not exist, c9s does not silently fall back to global defaults.
The Node remains unrealized until that explicit reference resolves.

## Profiles generated from Topology

The [Topology compiler](/docs/concepts/topology) normally creates one shared NodeProfile and
references it from every generated Node. A Node with distinct resource policy receives a complete
dedicated profile rather than a partial child profile.

## Related documentation

- [Resource and scheduling guide](/docs/guides/resource-management)
- [Image pull guide](/docs/guides/image-pull)
- [Service exposure guide](/docs/guides/expose-configuration)
- [NodeProfile reference](/docs/crd/node-profile)
