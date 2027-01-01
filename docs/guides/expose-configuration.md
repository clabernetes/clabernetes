---
title: Service exposure
description: Configure how c9s exposes network nodes through Kubernetes Services.
---

By default, Clabernetes creates a LoadBalancer Service for each node and exposes a set of common
network management ports. Set `exposeType` on a Topology or NodeProfile to pick another Service
type, or to turn the expose Service off. [Service Types](#service-types) covers each mode.

## How exposure works

A device runs in its Pod's own network namespace, so every port the node listens on is
already bound at the Pod address. To make the device's ports available outside of the k8s cluster
the Kubernetes Service is used. C9s maintains a [list](#ports-exposed-by-default) of ports that is exposed **by default** for each and every node (when no explicit port list is set)
and the `LoadBalancer` service is the default service type we use.

In a nutshell, the service exposure follow this logic:

1. The default management port list (see the table below) is exposed unless
   `disableAutoExpose: true` is set or a user-crafter list of ports is provided.
2. Anything outside that list (a custom app on 8080, iperf3 on 5201) has to be named in the
   node's `ports` (ports the imported kind plan itself declares on the container are
   automatically exposed unless auto-expose is disabled).
3. Each destination port is recorded in the Node's `status.exposedPorts`. That status is the
   source of truth the node's expose Service (named after the node itself) is programmed
   from.

### Ports exposed by default

These are the ports c9s adds automatically. `disableAutoExpose: true` removes all of them:

| Port | Protocol | Service | Default `appProtocol` |
| ------ | ---------- | --------- | --------- |
| 21 | TCP | FTP | `ftp` |
| 22 | TCP | SSH | `ssh` |
| 23 | TCP | Telnet | `telnet` |
| 80 | TCP | HTTP | `http` |
| 161 | UDP | SNMP | `snmp` |
| 443 | TCP | HTTPS | `https` |
| 830 | TCP | NETCONF over SSH | `netconf-ssh` |
| 5000 | TCP | vrnetlab QEMU telnet | `telnet` |
| 5900 | TCP | VNC | `rfb` |
| 6030 | TCP | gNMI (Arista default) | `c9s.run/gnmi` |
| 9339 | TCP | gNMI/gNOI | `c9s.run/gnmi` |
| 9340 | TCP | gRIBI | `c9s.run/gribi` |
| 9559 | TCP | P4RT | `c9s.run/p4runtime` |
| 50052 | TCP | gNMI (Nokia EDA discovery) | `c9s.run/gnmi` |
| 57400 | TCP | gNMI (Nokia default) | `c9s.run/gnmi` |
| 57410 | TCP | gNMI (Nokia EDA management) | `c9s.run/gnmi` |

In every mode except [NodePort](#nodeport), clients connect to the node's natural port. The
Service listens on the destination port and forwards to that same port on the device Pod.

Each declared `alias` adds a headless Service that selects the node's Pod under the
alias name.

An expose Service forwards to its node whether or not the node is ready, so a node answers as
soon as its operational. Readiness is reported on the Node and does not gate access: a node
that is still booting, or whose configuration no longer passes its health check, stays reachable
at its exposed address.

Nodes that share one Pod through `network-mode: container:<primary>` share one port space. A
port an image exposes is kept for the first member that brings it, an explicit `ports` entry
takes precedence over an image-exposed port, and two members declaring the same explicit port
fail planning.

## Configure Exposure Policy

Ports you select are being configured on whichever [Service type](#service-types) `exposeType` selects and there are several ways how you can configure which Service is gonna be used for expose. It depends on if you operate on individual c9s Node resources, or provide a clab topology as an input.

### NodeProfile Configuration

When defining c9s Nodes individually, you configure exposure through an explicitly referenced, same-namespace located
[NodeProfile](/docs/crd/node-profile#spec-expose-exposetype) resource. Profiles are not selected by labels and are not merged:

```yaml
apiVersion: c9s.run/v1alpha1
kind: NodeProfile
metadata:
  name: internal-access
spec:
  expose:
    exposeType: ClusterIP
---
apiVersion: c9s.run/v1alpha1
kind: Node
metadata:
  name: srl1
spec:
  profileRef:
    name: internal-access # referring to the NodeProfile above
  kind: nokia_srlinux
  image: ghcr.io/nokia/srlinux:latest
```

> One NodeProfile can apply the same exposure policy to multiple Nodes. A direct Node without a
> `profileRef`, or whose referenced profile omits `exposeType`, uses the built-in `LoadBalancer`
> default. A Topology instead applies `spec.expose` topology-wide and compiles it into each generated
> NodeProfile.

The configuration above will expose all ports from the [default list](#ports-exposed-by-default) using the ClusterIP service type.

### Topology Configuration

If you manipulate with the Topology resource, you can change the expose service type and the list of ports directly via this resources's spec:

```yaml
apiVersion: c9s.run/v1alpha1
kind: Topology
metadata:
  name: minimal-ports
spec:
  expose:
    exposeType: NodePort
  definition:
    containerlab: |
      name: minimal
      topology:
        nodes:
          srl1:
            kind: nokia_srlinux
            image: ghcr.io/nokia/srlinux:latest
            ports:
              - 8030/tcp
              - 111/tcp
```

This config results **all ports from the default list** and the two explicitly added ports being exposed for the `srl1` node using the `NodePort` service.

### Disabling Auto-Expose

Select exactly which ports are exposed:

```yaml
apiVersion: c9s.run/v1alpha1
kind: Topology
metadata:
  name: minimal-ports
spec:
  expose:
    disableAutoExpose: true
  definition:
    containerlab: |
      name: minimal
      topology:
        nodes:
          srl1:
            kind: nokia_srlinux
            image: ghcr.io/nokia/srlinux:latest
            ports:
              - 22/tcp    # SSH only
              - 57400/tcp # gNMI
```

Each entry is the destination port (the port the node itself listens on) with an optional
protocol. The Service listens on that port and targets it directly on the device Pod; docker
style `host:container` bindings are rejected on Nodes, and a Topology `definition:` normalizes
two-sided entries to their destination port.

Two things change:

- Only the ports defined in the containerlab topology are exposed
- The automatic port list is not added

## Service Types

### LoadBalancer (Default)

External access through a cloud load balancer:

```yaml
spec:
  expose:
    exposeType: LoadBalancer
```

- Provisions a cloud load balancer, or MetalLB on bare metal
- Each node gets an external IP address
- Ports are reachable from outside the cluster

### ClusterIP

Internal access from inside the cluster only:

```yaml
spec:
  expose:
    exposeType: ClusterIP
```

- No external IP is provisioned
- Reach a node at `<node>.<namespace>.svc.cluster.local`
- Good for in-cluster automation and testing

### NodePort

Publishes each exposed port on every cluster node, at a port the API server allocates from its
node port range:

```yaml
spec:
  expose:
    exposeType: NodePort
    disableAutoExpose: true
```

- The API server allocates each `nodePort` from its configured range (`30000-32767` by default,
  or whatever `--service-node-port-range` sets). c9s never asks for a particular port.
- Clients connect to the allocated node port, not to the device's natural port.
- No load balancer controller is involved, and no load balancer address is reported.
- An allocation survives reconciliation, so a node keeps its ports while it exists.

To find the port to use, read the expose Service (named after the node) and take the `nodePort`
for the device port you want:

```shell
kubectl -n <namespace> get service <node-name> \
  -o jsonpath='{range .spec.ports[*]}{.port}{" -> "}{.nodePort}{"\n"}{end}'
```

Connect to `<any-cluster-node-address>:<nodePort>`.

This mode also sidesteps a hazard in host-level load balancers. A cluster that serves
`LoadBalancer` Services that way, as k3s does with its built-in ServiceLB, binds **every Service
port on the cluster hosts** (`hostPort`). A node exposing `22` then takes over port 22 of the
hosts, and an SSH connection to a cluster node lands on the device instead. `NodePort` asks no
load balancer for anything.

#### The node-port range is shared by the whole cluster

Every exposed port of every node on a `NodePort` Service consumes one node port, and so does each
port on a `LoadBalancer` Service that allocates node ports (the default). `ClusterIP` and
`Headless` Services consume none. The range holds 2768 by default.

c9s exposes every port a device image declares, on top of the default management list. Images
that declare many ports use up the range quickly: the vrnetlab-style VM images of Arrcus and
Juniper declare 100 ports (`10000-10099`) in addition to the management set, so each such node
consumes about 116 node ports. A 38-node topology of them needs over 4000, more than the whole
range, and less on a cluster that already runs other labs. Creating the Service for the nodes
past the limit fails with `range is full`. The reconcile retries and those nodes' Services are not
created until node ports are freed.

The affected Nodes report it as `PlanApplied=False` with reason `ServiceApplyFailed` and the API
error in the message:

```bash
kubectl -n <namespace> describe node.c9s.run <node-name> | grep -A2 PlanApplied
# ... reconciling expose Service of Node "<node-name>": Internal error occurred: failed to
# allocate a nodePort: range is full; the device Deployment was already applied, only its
# Services could not be applied
```

The device workload is unaffected: it was applied before the Services and keeps running, so the
node is still reachable inside the cluster. Only its expose Service is missing. A Service the API
server rejects as invalid instead reports `ServiceInvalid`, which needs a spec change rather than
free node ports.

To keep a large topology inside the range, list only the ports you need and turn automatic
exposure off. That drops both the image-declared ports and the default list, so include SSH if
you need it:

```yaml
spec:
  expose:
    disableAutoExpose: true
  # on each Node (or `ports` in a containerlab definition):
  ports:
    - 22/tcp
    - 830/tcp
    - 9339/tcp
```

### Headless

Direct Pod access through DNS, without load balancing:

```yaml
spec:
  expose:
    exposeType: Headless
```

- Creates a headless Service (`clusterIP: None`)
- DNS queries return Pod IPs instead of a virtual service IP
- kube-proxy does no load balancing or proxying
- Useful when a client must reach the Pod address directly

### None

No per-node expose Service:

```yaml
spec:
  expose:
    exposeType: None
```

- Skips exposed-port allocation and removes an existing owned expose Service
- Leaves fabric and alias Services in place
- Re-enable exposure by selecting `LoadBalancer`, `ClusterIP`, `Headless`, or `NodePort`

## Using Management IPs

With `useNodeMgmtIpv4Address`, each node's LoadBalancer Service requests the node's management
IPv4 address as its load balancer address. The address you reach a device at from outside the
cluster is then the address its management interface is configured with, the one reported in
`status.directManagement.ipv4`: either the node's pinned `mgmt-ipv4`, or the address c9s allocated
from the management subnet.

### IPv4 Management IP

```yaml
apiVersion: c9s.run/v1alpha1
kind: Topology
metadata:
  name: routed-mgmt
spec:
  expose:
    exposeType: LoadBalancer
    useNodeMgmtIpv4Address: true
  definition:
    containerlab: |
      name: routed-mgmt
      mgmt:
        ipv4-subnet: 10.100.1.0/24  # must be inside the LoadBalancer address pool
      topology:
        nodes:
          srl1:
            kind: nokia_srlinux
            image: ghcr.io/nokia/srlinux:latest
            mgmt-ipv4: 10.100.1.10  # pinned: this becomes the LoadBalancer IP
          srl2:
            kind: nokia_srlinux
            image: ghcr.io/nokia/srlinux:latest  # allocated: its address becomes the LoadBalancer IP
```

For direct resources, set `spec.expose.useNodeMgmtIpv4Address: true` on the NodeProfile those
Nodes reference, next to its `spec.mgmt` subnet.

To confirm the provider assigned the address you asked for, compare the two status fields:

```bash
kubectl get nodes.c9s.run srl2 \
  -o jsonpath='{.status.directManagement.ipv4}{"\n"}{.status.exposedPorts.loadBalancerAddress}{"\n"}'
```

### IPv6 Management IP

```yaml
spec:
  expose:
    exposeType: LoadBalancer
    useNodeMgmtIpv6Address: true
```

This requests the node's management IPv6 address (`status.directManagement.ipv6`). IPv6
management addresses exist only when the management policy declares an `ipv6-subnet`. With both
options set, the IPv4 address is requested.

**Requirements:**

- The LoadBalancer provider must honor `Service.spec.loadBalancerIP`. MetalLB, Cilium LB IPAM, and
  kube-vip do; most cloud providers ignore it. The field is deprecated upstream but still served.
- The provider's address pool must contain the management addresses. Make the management subnet,
  or its `ipv4-range`, part of the pool; a requested address outside the pool leaves the Service
  pending.
- The management subnet is per namespace, while the address pool is cluster-wide. Give every lab
  namespace that uses this option its own management subnet; the default `172.20.20.0/24` is the
  same in every namespace.
- A node with no management address of the selected family, for example when management is
  disabled, gets an address assigned by the provider.

Allocated addresses survive Pod restarts and rescheduling. A node that is deleted and recreated
gets a new address, and its Service asks for the new one. Pin `mgmt-ipv4` where an address must
survive recreation.

Matching the load balancer address to the management address does not change how traffic reaches
the device. It still arrives through the node's Pod, the device sees the Pod-local gateway as the
client, and traffic the device starts leaves through the Pod's address. See
[Reaching a node from the rest of the cluster](management-network.md#reaching-a-node-from-the-rest-of-the-cluster).

**Use cases:**

- Devices reachable at their management address from outside the cluster
- Consistent IP addressing across topology deployments
- DNS pre-configuration
## Examples Comparison

| Configuration | Services Created | External Access | Port Control |
| -------------- | ------------------ | ----------------- | -------------- |
| Default | LoadBalancer | Yes | Auto + Manual |
| `disableAutoExpose: true` | LoadBalancer | Yes | Manual only |
| `exposeType: ClusterIP` | ClusterIP | No | Auto + Manual |
| `exposeType: NodePort` | NodePort | Yes, on an allocated node port | Auto + Manual |
| `exposeType: Headless` | Headless (clusterIP: None) | No | Auto + Manual |
| `exposeType: None` | No expose Service | No | N/A |

## Accessing Nodes

### With LoadBalancer

```bash
# Get service IPs
kubectl get svc -l c9s.run/topologyServiceType=expose

# SSH to node
ssh admin@<EXTERNAL-IP>

# gNMI to node
gnmic -a <EXTERNAL-IP>:57400 -u admin -p NokiaSrl1! capabilities
```

### With ClusterIP

```bash
# From within the cluster (e.g., from a debug pod)
kubectl run debug --rm -it --image=alpine -- sh
apk add openssh-client
ssh admin@srl1.default.svc.cluster.local
```

### With NodePort

[NodePort](#nodeport) explains how to read the allocated port. Connect to it at any cluster-node
address.

### With Headless

```bash
# From within the cluster - DNS returns pod IPs directly
kubectl run debug --rm -it --image=alpine -- sh
apk add openssh-client bind-tools

# DNS lookup returns pod IP(s) instead of a virtual service IP
nslookup srl1.default.svc.cluster.local

# Connect directly to the pod
ssh admin@srl1.default.svc.cluster.local
```

### With No Services

```bash
# Access via the Pod directly (not recommended for production). The deployment is named after
# the node, and unqualified exec targets the device application container.
kubectl exec -it deploy/srl1 -- sr_cli
```

### Porting containerlab topologies

In Containerlab, all ports on a given node are reachable from the host, without user's explicit configuration. For example, a `gnmic` node in containerlab will have its Prometheus scraping socket reachable from the host, without you configuring it in the `ports` section.

This approach does not work in k8s, to enable the cross pod communication or accessing the pods ports outside of a cluster you need to expose the ports explicitly. But if you want to keep a single clab topology working in `clab` and in `c9s` you may just use the c9s definition label like so:

```yaml
topology:
  nodes:
    gnmic:
      kind: linux
      image: ghcr.io/openconfig/gnmic:latest
      labels:
        c9s.run/exposePorts: "9273/tcp,8125/udp"
```

This label will do nothing in Containerlab, but in c9s it will instruct the controller to expose the given ports.

The value is a comma-separated list using the same destination-port grammar as `Node.spec.ports`.
Each entry is a destination port with an optional `tcp` or `udp` protocol. The c9s topology
compiler consumes all entries into `Node.spec.ports`; the label is not
copied to Kubernetes labels.

The label only declares which ports the c9s Service exposes, and the NodeProfile still decides the
[Service type](#service-types) and whether exposure is enabled.

## Application-protocol hints

Each expose Service port can carry `spec.ports[].appProtocol` to identify the application using
that endpoint. The defaults above are matched by destination port and transport, including when
an explicit Node port or image metadata selects the port. A port with no built-in mapping omits
the hint unless you supply an override. Fabric, alias, and management-mesh Services do not
receive these hints.

These values describe the endpoint; c9s does not change the device configuration, transport,
routing, or exposed port set. Kubernetes mirrors the hint to the corresponding EndpointSlices.
Controllers that understand an application protocol may use it to configure protocol-specific
behavior; see the [Kubernetes application-protocol documentation](https://kubernetes.io/docs/concepts/services-networking/service/#application-protocol).

Port 5000/TCP is identified as `telnet` because it serves the vrnetlab QEMU console. Port 22/TCP
remains `ssh`, including SSH File Transfer Protocol (SFTP) sessions carried as an SSH subsystem.
RDP and a separate SFTP endpoint are not part of the automatic port set.

### Direct Node overrides

Set `spec.appProtocols` on a Node to replace or suppress a hint:

```yaml
apiVersion: c9s.run/v1alpha1
kind: Node
metadata:
  name: srl1
spec:
  kind: nokia_srlinux
  image: ghcr.io/nokia/srlinux:latest
  appProtocols:
    - port: 57400/tcp
      appProtocol: kubernetes.io/h2c
    - port: 443/tcp
      appProtocol: ""
```

This example describes gNMI configured for cleartext HTTP/2 and suppresses the HTTPS hint on port
443. Each entry requires both fields. `port` must be a canonical destination key from `1/tcp` to
`65535/tcp`, or the equivalent lowercase `udp` form; host bindings, ranges, and duplicate keys are
rejected. A non-empty `appProtocol` replaces the default. An empty string omits the Service field,
while removing the entry restores any built-in default.

An override does not select a port for exposure. Use `spec.ports` or `c9s.run/exposePorts` to select
an additional port, and keep exposure policy on the NodeProfile. c9s reconciles added, changed,
and suppressed hints on existing expose Services while preserving allocated NodePorts.

### Topology overrides and inheritance

Use the reserved `c9s.run/appProtocols` label in a Containerlab definition:

```yaml
topology:
  defaults:
    kind: nokia_srlinux
    image: ghcr.io/nokia/srlinux:latest
    labels:
      c9s.run/appProtocols: "57400/TCP=kubernetes.io/h2c,443/tcp=https"
  nodes:
    srl1: {}
    srl2:
      labels:
        c9s.run/appProtocols: "57400/tcp="
```

The comma-separated entries use `<port-definition>=<appProtocol>`. The source syntax accepts
uppercase transport and an omitted transport (TCP), then normalizes keys to the Node API form.
An empty right-hand side suppresses the hint. Empty entries, missing `=`, malformed ports,
invalid non-empty names, and duplicate keys after normalization fail compilation with a diagnostic
identifying the Node and entry.

The directive inherits through defaults, kinds, groups, and Node labels using normal Containerlab
label precedence. A more specific directive replaces the entire inherited value. In this example,
`srl2` suppresses the gNMI hint and retains the built-in `https` hint on 443; it does not inherit the
other entries from the defaults label.

The topology compiler consumes this label into `Node.spec.appProtocols`
and removes it from emitted metadata. It adds no `spec.ports` entries and does not override
`disableAutoExpose` or `exposeType`. Local Containerlab treats it as an inert label.

### Protocol names and TLS

Non-empty values must follow Kubernetes qualified-name syntax: a name of at most 63 characters,
optionally preceded by a lowercase DNS subdomain of at most 253 characters and `/`. The name
starts and ends with an alphanumeric character and may contain `-`, `_`, and `.` internally.
DNS labels must be non-empty, use lowercase alphanumerics and hyphens, and start and end with an
alphanumeric character.

Unprefixed values are reserved for [IANA service names](https://www.iana.org/assignments/service-names-port-numbers/),
such as `ssh`, `http`, and `netconf-ssh`. Custom names require a DNS prefix, for example
`example.com/metrics`. c9s validates the syntax of user values but does not check their IANA
registration. Kubernetes-defined names such as `kubernetes.io/h2c` retain their defined meaning.

The default device gRPC hints (`c9s.run/gnmi`, `c9s.run/gribi`, and `c9s.run/p4runtime`) describe the
application without requesting generic HTTP or HTTPS handling. When device certificates or mutual
TLS must reach the client unchanged, configure any ingress or service mesh for TLS pass-through;
the hint alone does not enforce this. Select `kubernetes.io/h2c` only when the device endpoint is
configured for cleartext HTTP/2. Select `https` on a gRPC port only when the endpoint uses TLS and
termination by an intermediary is acceptable. These overrides describe an existing device setup;
they do not enable or disable TLS on the device.

## See also

- [CRD Reference: Expose Fields](/docs/crd/topology)
- [Examples: Expose Configurations](https://github.com/clabernetes/clabernetes/tree/main/examples/expose)
