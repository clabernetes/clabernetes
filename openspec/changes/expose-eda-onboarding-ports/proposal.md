## Why

Nokia EDA onboards an SR Linux node over gNMI on port 50052 and manages it afterwards on port
57410. Under containerlab both ports are reachable because every port of a node answers at its
management address. A c9s node answers only on declared management ports: those are the ports
its expose Service carries and the ports translated from the Pod address to the device. Neither
EDA port is in the default management-port set, so EDA cannot onboard a c9s SR Linux node unless
every node declares both ports by hand.

## What Changes

- Add 50052/TCP (Nokia EDA discovery) and 57410/TCP (Nokia EDA management) to the default
  management-port set. With automatic exposure enabled, every Node's expose Service carries both
  ports and both are translated to the device's management address.
- Give both ports the `c9s.run/gnmi` application-protocol hint.
- Update the `disableAutoExpose` API description, the service-exposure guide and example, and the
  generated CRDs, OpenAPI output, and CRD documentation views.
- Add a Nokia EDA guide covering what an EDA-managed lab needs: both ports, and
  `useNodeMgmtIpv4Address` so that the address EDA dials is the node's management address.
- No API fields are added or removed.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `service-exposure`: The default management-port set, and with it the automatically exposed
  ports and their application-protocol hints, gains the two Nokia EDA ports.

## Impact

- The node controller's default management-port list, which feeds expose Service rendering, the
  Node's `status.exposedPorts`, and the management inbound translations in the device plan.
- Every Node with automatic exposure gains two Service ports. Device plans change, so existing
  device Pods roll when the controller is upgraded; an upgrade already rolls them because the Pod
  template carries the runtime revision.
- The `e2e/topology/basic` golden fixtures list the new ports.
- Nodes with `disableAutoExpose: true` are unaffected.
