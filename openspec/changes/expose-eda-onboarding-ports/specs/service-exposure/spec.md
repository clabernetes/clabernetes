## ADDED Requirements

### Requirement: Automatic exposure reaches the Nokia EDA ports

The default management-port set SHALL include 50052/TCP, the port Nokia EDA onboards an SR Linux
node on, and 57410/TCP, the port Nokia EDA manages an onboarded SR Linux node on. Unless
`disableAutoExpose` is set, a Node's expose Service SHALL carry both ports, the Node's
`status.exposedPorts` SHALL record both, and a connection to either port on the Service or the
Pod address SHALL terminate on the device at its management address.

The two ports SHALL be selected the same way as every other default management port: they MUST
NOT depend on the Node's kind, and they MUST NOT be added when `disableAutoExpose` is set unless
the Node declares them.

#### Scenario: Onboard a new SR Linux node

- **WHEN** an SR Linux Node with automatic exposure is ready and has not been onboarded
- **THEN** a client outside the Pod completes a gNMI request on port 50052 of the Node's expose
  Service

#### Scenario: Manage an onboarded SR Linux node

- **WHEN** Nokia EDA has onboarded an SR Linux Node with automatic exposure and replaced its
  configuration
- **THEN** Nokia EDA reaches the device on port 57410 of the Node's expose Service and reports the
  node synchronized

#### Scenario: Automatic exposure is disabled

- **WHEN** a Node sets `disableAutoExpose` and declares neither port
- **THEN** its expose Service carries neither 50052/TCP nor 57410/TCP

#### Scenario: Declare the ports with automatic exposure disabled

- **WHEN** a Node sets `disableAutoExpose` and declares `50052/tcp` and `57410/tcp` in `ports`
- **THEN** its expose Service carries both ports

## MODIFIED Requirements

### Requirement: Expose Service ports carry application-protocol hints

For every selected Service port matching a member of the default management-port set by
destination port and transport, the system SHALL set `Service.spec.ports[].appProtocol` to the
following value. The mapping SHALL apply regardless of whether the selected port originated from
automatic exposure, an explicit Node declaration, or imported image metadata.

| Destination port | Transport | `appProtocol` |
| ---: | --- | --- |
| 21 | TCP | `ftp` |
| 22 | TCP | `ssh` |
| 23 | TCP | `telnet` |
| 80 | TCP | `http` |
| 161 | UDP | `snmp` |
| 443 | TCP | `https` |
| 830 | TCP | `netconf-ssh` |
| 5000 | TCP | `telnet` |
| 5900 | TCP | `rfb` |
| 6030 | TCP | `c9s.run/gnmi` |
| 9339 | TCP | `c9s.run/gnmi` |
| 9340 | TCP | `c9s.run/gribi` |
| 9559 | TCP | `c9s.run/p4runtime` |
| 50052 | TCP | `c9s.run/gnmi` |
| 57400 | TCP | `c9s.run/gnmi` |
| 57410 | TCP | `c9s.run/gnmi` |

The system MUST use unprefixed names only for the corresponding IANA service, MUST use the
Kubernetes-defined `kubernetes.io/h2c` value only when explicitly selected for cleartext HTTP/2,
and MUST retain an implementation-defined prefix for the default device gRPC application hints.
Application-protocol hints MUST NOT change port selection, transport, routing, TLS termination, or
device traffic.

#### Scenario: Render the standard protocol defaults

- **WHEN** an expose Service contains ports from the default management-port set
- **THEN** each matching Service port carries the exact `appProtocol` value in the default mapping

#### Scenario: Preserve a hint when an explicit source claims a default port

- **WHEN** a Node declaration or imported image port claims the same destination and transport as
  a default management port
- **THEN** the resulting single Service port retains the mapped default `appProtocol`

#### Scenario: Identify the QEMU console by its actual protocol

- **WHEN** the expose Service contains the vrnetlab QEMU console on port 5000/TCP
- **THEN** its `appProtocol` is `telnet` rather than the IANA service assigned to port 5000

#### Scenario: Identify SSH File Transfer traffic as SSH

- **WHEN** the expose Service contains port 22/TCP
- **THEN** its `appProtocol` is `ssh` and no separate SFTP application protocol is asserted

#### Scenario: Identify the Nokia EDA ports as gNMI

- **WHEN** the expose Service contains port 50052/TCP or 57410/TCP
- **THEN** its `appProtocol` is `c9s.run/gnmi`

#### Scenario: Leave an unknown port unspecified

- **WHEN** a selected Service port has no built-in mapping and no Node override
- **THEN** the Service port omits `appProtocol`
