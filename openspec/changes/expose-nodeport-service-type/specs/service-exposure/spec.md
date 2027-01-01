## MODIFIED Requirements

### Requirement: Expose type is the single Service exposure mode

The system SHALL use `exposeType` as the only API field controlling the kind or absence of a
Node's expose Service. The accepted values SHALL be `LoadBalancer`, `ClusterIP`, `Headless`,
`NodePort`, and `None`; the Topology and NodeProfile schemas MUST reject the removed
`disableExpose` field.

#### Scenario: Disable exposure

- **WHEN** a Node's effective profile sets `exposeType: None`
- **THEN** the system allocates no exposed ports and creates no expose Service for that Node

#### Scenario: Reject the removed boolean

- **WHEN** a user applies a Topology or NodeProfile manifest containing `disableExpose`
- **THEN** the structural schema rejects the unknown field

### Requirement: Exposure modes render their declared Kubernetes Service form

The system SHALL render `LoadBalancer` as a Kubernetes `LoadBalancer` Service, `ClusterIP` as an
ordinary Kubernetes `ClusterIP` Service, `Headless` as a Kubernetes `ClusterIP` Service whose
`clusterIP` is `None`, and `NodePort` as a Kubernetes `NodePort` Service whose ports never pin a
`nodePort`, so the API server allocates each from its configured node port range. When no explicit
NodeProfile exposure mode is available, the system SHALL use the built-in `LoadBalancer` default;
global Config SHALL NOT be presented as an exposure-mode configuration source.

#### Scenario: Use the built-in default

- **WHEN** a directly authored Node has no `profileRef`
- **THEN** its non-empty exposed-port allocation is realized by a `LoadBalancer` expose Service

#### Scenario: Render a ClusterIP expose Service

- **WHEN** the effective NodeProfile sets `exposeType: ClusterIP` and the Node has exposed ports
- **THEN** the Node's expose Service has Kubernetes type `ClusterIP` with an allocated virtual IP

#### Scenario: Render a headless expose Service

- **WHEN** the effective NodeProfile sets `exposeType: Headless` and the Node has exposed ports
- **THEN** the Node's expose Service has Kubernetes type `ClusterIP` and `clusterIP: None`

#### Scenario: Render a LoadBalancer expose Service

- **WHEN** the effective NodeProfile sets `exposeType: LoadBalancer` and the Node has exposed ports
- **THEN** the Node's expose Service has Kubernetes type `LoadBalancer`

#### Scenario: Render a NodePort expose Service

- **WHEN** the effective NodeProfile sets `exposeType: NodePort` and the Node has exposed ports
- **THEN** the Node's expose Service has Kubernetes type `NodePort`, requests no particular
  `nodePort` for any port, and asks no load balancer controller for anything

### Requirement: User documentation describes the effective exposure contract

The guide MUST document all exposure modes together in its Service Types section, including the
default and configuration paths. Other sections MUST link there rather than duplicate a mode's
full description. The guide also retains the expose/internal distinction and the `disableExpose`
migration.

#### Scenario: Compare the exposure modes

- **WHEN** a user reads the service-exposure guide to choose an exposure mode
- **THEN** the Service Types section lists all accepted values and describes their connectivity

#### Scenario: Configure direct resources from documentation

- **WHEN** a user follows the service-exposure guide for directly authored resources
- **THEN** the example places `exposeType` on a NodeProfile and references it through the Node's
  same-namespace `profileRef`

#### Scenario: Migrate a disabled manifest

- **WHEN** a user reads the upgrade guidance for a manifest containing `disableExpose: true`
- **THEN** the guidance instructs them to replace it with `exposeType: None` before upgrading

## ADDED Requirements

### Requirement: Exposure allocation status matches the effective mode

Reconciliation SHALL preserve API-server-allocated node ports across ordinary NodePort and
LoadBalancer Service updates. `status.exposedPorts.loadBalancerAddress` SHALL be reported only for
a LoadBalancer expose Service and MUST NOT retain an old address after a mode change.

#### Scenario: Keep the allocated node port

- **WHEN** an existing NodePort expose Service is reconciled without changing its port name or
  transport
- **THEN** its API-server-allocated `nodePort` is preserved

#### Scenario: Change from LoadBalancer to NodePort

- **WHEN** a Node's LoadBalancer expose Service changes to `exposeType: NodePort`
- **THEN** the Node's `loadBalancerAddress` is cleared and its node ports remain allocated

### Requirement: Documentation explains the shared node-port budget

NodePort documentation SHALL cover discovering and connecting to the allocated port rather than
the device's natural port. It SHALL distinguish NodePort and node-port-allocating LoadBalancer
Services from ClusterIP and Headless Services in the shared-range budget, and explain how to trim
ports when the range is insufficient.

#### Scenario: Connect using the allocated port

- **WHEN** a user needs to reach a Node using `exposeType: NodePort`
- **THEN** the documentation explains how to map the device's destination port to the allocated
  `nodePort` on its expose Service

#### Scenario: Budget a large topology

- **WHEN** a user evaluates the node-port capacity needed by a topology
- **THEN** the documentation distinguishes the Service types that consume node ports and explains
  how to reduce consumption with `disableAutoExpose` and explicit ports
