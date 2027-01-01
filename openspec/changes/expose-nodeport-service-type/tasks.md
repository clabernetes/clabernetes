# Tasks

## 1. API and rendering

- [x] 1.1 Add `NodePort` to the Topology and NodeProfile exposure enums; regenerate the CRD and OpenAPI artifacts and verify the enum test passes.
- [x] 1.2 Render `NodePort` as a Kubernetes NodePort Service without requesting a `nodePort`; verify the rendered type and unpinned ports with unit tests.

## 2. Allocation and status transitions

- [x] 2.1 Keep allocated node ports across Service updates and clear the old LoadBalancer address on a switch to NodePort or another non-LoadBalancer mode; verify both directions of the address behavior with the transition unit test.

## 3. Documentation and example

- [x] 3.1 Add a NodePort topology example and update the example directory's mode list and documentation to include it.
- [x] 3.2 Consolidate all per-mode documentation under Service Types, including the NodePort connection and allocation guidance, and remove the duplicated mode sections elsewhere.
- [x] 3.3 Update the NodeProfile concept and examples-index mode enumerations; verify there is no remaining list that omits NodePort.
- [x] 3.4 Run `make check-docs` and verify all documentation links and headings resolve.

## Workflow follow-up

- Archive the change after review, applying its specification delta and preserving the EDA change's independent work.
