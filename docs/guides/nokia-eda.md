---
title: Nokia EDA
description: Onboard the SR Linux nodes of a c9s lab into Nokia EDA.
---

Nokia EDA can manage the SR Linux nodes of a c9s lab the same way it manages a containerlab lab:
as nodes that run outside of EDA's own simulation. This guide covers what a lab needs so that EDA
can reach and onboard its nodes. The EDA side is described in the EDA
[containerlab integration guide](https://docs.eda.dev/26.8/user-guide/containerlab-integration/).

## What EDA needs from a node

EDA talks to an SR Linux node on two gRPC ports:

| Port | Used for |
| --- | --- |
| 50052 | Discovery. EDA onboards the node here and installs its TLS profile. |
| 57410 | Management. EDA configures and monitors the onboarded node here. |

The default SR Linux configuration already contains both gRPC servers, and c9s exposes both
ports as part of the
[auto-exposed ports](expose-configuration.md#disable-auto-expose-disableautoexpose-true). With
`disableAutoExpose: true`, list both ports in the node's `ports`.

EDA writes the address it dials onto the node as the static address of its management interface.
The address EDA reaches a node at therefore has to be the node's own management address. Set
`useNodeMgmtIpv4Address` so that each node's LoadBalancer address is its management address, and
choose a management subnet inside the LoadBalancer address pool. See
[Using management IPs](expose-configuration.md#using-management-ips) for the requirements.

Do not set a `startup-config` on nodes that EDA manages. EDA replaces the node configuration with
the one it computes.

## Lab topology

```yaml
apiVersion: c9s.run/v1alpha1
kind: Topology
metadata:
  name: fabric
  namespace: fabric
spec:
  expose:
    useNodeMgmtIpv4Address: true
  definition:
    containerlab: |
      name: fabric
      mgmt:
        ipv4-subnet: 10.100.1.0/28  # must be inside the LoadBalancer address pool
      topology:
        kinds:
          nokia_srlinux:
            image: ghcr.io/nokia/srlinux:26.7.1
        nodes:
          spine1:
            kind: nokia_srlinux
            type: ixr-d3l
          leaf1:
            kind: nokia_srlinux
            type: ixr-d2l
          leaf2:
            kind: nokia_srlinux
            type: ixr-d2l
        links:
          - endpoints: ["leaf1:e1-49", "spine1:e1-1"]
          - endpoints: ["leaf2:e1-49", "spine1:e1-2"]
```

Use an SR Linux version that your EDA release has a schema profile for, and a full version tag
such as `26.7.1`. EDA compares the version in the NodeProfile with the one the node reports.

Once the nodes are ready, confirm that every LoadBalancer address equals the management address:

```bash
kubectl -n fabric get nodes.c9s.run -o custom-columns=\
'NAME:.metadata.name,MGMT:.status.directManagement.ipv4,GATEWAY:.status.directManagement.ipv4Gateway,LB:.status.exposedPorts.loadBalancerAddress'
```

```text
NAME     MGMT             GATEWAY       LB
leaf1    10.100.1.2/28    10.100.1.1    10.100.1.2
leaf2    10.100.1.3/28    10.100.1.1    10.100.1.3
spine1   10.100.1.4/28    10.100.1.1    10.100.1.4
```

## EDA resources

Create the NodeProfile, NodeUser, TopoNode, Interface, and TopoLink resources as the EDA guide
describes. These values come from the c9s lab:

| EDA field | Value |
| --- | --- |
| NodeProfile `spec.port` | `57410` |
| TopoNode `spec.productionAddress.ipv4` | The `MGMT` column, including the prefix length |
| Init `spec.mgmt.staticRoutes` next hop | The `GATEWAY` column |
| TopoNode `spec.platform` | The platform of the node `type`, for example `7220 IXR-D2L` for `ixr-d2l` |

```yaml
apiVersion: bootstrap.eda.nokia.com/v1
kind: Init
metadata:
  name: init-base
  namespace: fabric-eda
spec:
  commitSave: true
  mgmt:
    staticRoutes:
      - prefix: 0.0.0.0/0
        nextHop: 10.100.1.1
---
apiVersion: core.eda.nokia.com/v1
kind: TopoNode
metadata:
  name: leaf1
  namespace: fabric-eda
  labels:
    eda.nokia.com/role: leaf
    eda.nokia.com/security-profile: managed
spec:
  nodeProfile: srlinux-26.7.1
  operatingSystem: srl
  platform: 7220 IXR-D2L
  version: 26.7.1
  productionAddress:
    ipv4: 10.100.1.2/28
```

`clab-connector` automates these resources for containerlab. It reads containerlab's
`topology-data.json` and pings every node first. A c9s lab does not produce that file, and a
LoadBalancer address answers on its exposed ports only, so it does not answer ping.

## Verify

```bash
kubectl -n fabric-eda get toponodes
```

```text
NAME     PLATFORM       VERSION   OS    ONBOARDED   MODE   NPP         NODE
leaf1    7220 IXR-D2L   26.7.1    srl   true               Connected   Synced
leaf2    7220 IXR-D2L   26.7.1    srl   true               Connected   Synced
spine1   7220 IXR-D3L   26.7.1    srl   true               Connected   Synced
```

If a node stays `NotOnBoarded`, check that EDA reaches it on port 50052. Test the port rather
than pinging the address, because a LoadBalancer address does not answer ping:

```bash
kubectl -n eda-system exec deploy/eda-toolbox -- nc -zv -w 3 10.100.1.2 50052
```

## After onboarding

- EDA owns the node configuration. It removes the discovery server, so of the two EDA ports an
  onboarded node answers on 57410 only. Before onboarding it is the other way around: port 57410
  opens once EDA has installed its TLS profile.
- A restarted Pod without [persistence](persistence.md) starts SR Linux with its default
  configuration and the same management address. EDA notices, onboards the node again, and
  restores its configuration without any action.

## Related

- [Service exposure](expose-configuration.md)
- [Management network](management-network.md)
