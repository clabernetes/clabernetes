## 1. Default Management Ports

- [x] 1.1 Add 50052/TCP and 57410/TCP with the `c9s.run/gnmi` hint to the default
  management-port set, and update the test that pins the set.
- [x] 1.2 Add the two ports to the `e2e/topology/basic` golden Node and Service fixtures.

## 2. API Descriptions

- [x] 2.1 Add the ports to the `disableAutoExpose` description and regenerate CRDs, OpenAPI
  output, and CRD documentation views.

## 3. Documentation

- [x] 3.1 Add the ports to the auto-exposed port tables in the service-exposure guide and the
  expose example.
- [x] 3.2 Add a Nokia EDA guide covering the two ports, `useNodeMgmtIpv4Address`, the values the
  EDA resources take from the lab, and behavior after onboarding; verify `make check-docs`
  succeeds.

## 4. Validation

- [x] 4.1 Run the affected unit tests, `make test`, and `make lint`, and inspect formatter
  changes.
- [x] 4.2 Run `e2e/topology/basic` against a cluster running this change.
- [x] 4.3 On a cluster with Nokia EDA, onboard an SR Linux lab and verify the nodes report
  synchronized, an EDA fabric and bridge domain carry traffic between two clients, and a
  restarted node is onboarded again.
