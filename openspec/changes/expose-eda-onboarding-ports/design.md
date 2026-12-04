## Context

A direct device runs in its Pod's network namespace behind an interposed management address. A
port is reachable from outside the Pod only when it is declared: the declared set is both the
port list of the expose Service and the list of inbound translations from the Pod address to the
device. The default management-port set is one list in the node controller that feeds both, plus
the Service application-protocol hints.

The SR Linux default configuration, which comes unchanged from the pinned containerlab module,
already runs the `eda-discovery` gRPC server on 50052 and the `eda-mgmt` server on 57410. The
servers exist; the ports are simply not declared.

Observed against EDA 26.8.2 and SR Linux 26.7.1: before onboarding only 50052 answers, because
`eda-mgmt` needs a TLS profile that EDA installs. After onboarding EDA replaces the node
configuration, removes the discovery server, and answers on 57410 only. A node that restarts
without persisted state is onboarded again over 50052. Both ports are needed for the lifetime of
a node.

## Goals / Non-Goals

**Goals:**

- EDA reaches the discovery and management ports of a c9s SR Linux node without per-node port
  declarations.
- Document the remaining EDA requirement that is not a port: the dialed address must be the
  node's management address.

**Non-Goals:**

- Producing containerlab's `topology-data.json` for a c9s lab, or changing `clab-connector`.
- Answering ICMP on a Service address.
- Any SR Linux configuration change. The device configuration stays what containerlab generates.

## Decisions

### Add the ports to the shared default set

The two ports join the existing default management-port list.

Alternative: a kind-specific default, exposing the ports only on SR Linux Nodes. Rejected. The
default set is deliberately kind-independent and already carries vendor-specific ports for every
Node (6030 for Arista, 57400 for Nokia). c9s holds no kind-conditional code; kind behavior comes
only from the imported containerlab module, and that module declares no container ports for SR
Linux. A per-kind table would be the first of its kind for two Service ports.

Alternative: document `ports: [50052/tcp, 57410/tcp]` and change nothing. Rejected. It works
today, but containerlab topologies that onboard into EDA unchanged would silently fail on c9s,
and the failure (a node that never leaves `NotOnBoarded`) does not point at a missing port.

### Use the gNMI application-protocol hint

Both servers offer gNMI, gNSI, and (on 57410) gNOI over TLS. They get `c9s.run/gnmi`, the same
hint as the other device gRPC management ports, which describes the endpoint without asking an
intermediary for HTTP or TLS handling.

### Recommend `useNodeMgmtIpv4Address` rather than add an EDA mode

EDA writes the TopoNode production address onto the node as the static address of its management
interface. If that address is a Service address that differs from the device's management
address, the device stops owning the address c9s translates to and becomes unreachable. The
existing `useNodeMgmtIpv4Address` option already makes the LoadBalancer address equal the
management address, so the guide points at it instead of adding new API.

## Risks / Trade-offs

- [Two more Service ports on every auto-exposed Node, including non-Nokia kinds] → Same cost
  model as the existing vendor ports; `disableAutoExpose` remains the opt-out.
- [Plan inputs change, so device Pods roll on upgrade] → An upgrade already rolls every device
  Pod because the Pod template carries the runtime revision. No additional restart is caused.

## Migration Plan

Upgrade the controller. Existing Nodes with automatic exposure gain the two Service ports and
inbound translations when their Pods roll. Roll back by reinstalling the previous release; the
ports disappear with the next roll.
