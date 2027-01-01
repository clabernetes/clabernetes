## Context

Node exposure policy is resolved into a single per-Node Service, while port allocation and Service
status are recorded in Node status. The Service update path already carries API-server allocations
forward for both LoadBalancer and NodePort Services, but the API enum and rendering switch did not
accept NodePort.

See proposal.md for the operational motivation.

## Goals / Non-Goals

**Goals:**

- Expose the existing Kubernetes NodePort capability through the standard exposure policy.
- Make the allocated port discoverable and document the shared cluster-wide allocation budget.
- Maintain one authoritative per-mode reference in the user guide rather than duplicating modes
  across Exposure Options and Service Types.

**Non-Goals:**

- Pinning node ports or changing the cluster's configured allocation range.
- Changing default ports, automatic exposure policy, or the default Service type.
- Adding node-port allocations to Node status; the expose Service remains the allocation source.

## Decisions

### Render the native NodePort Service type

Add NodePort to the API enum and map it directly to the Kubernetes NodePort Service type. Do not
populate `nodePort`; this leaves allocation and range validation to the API server.

The existing update preparation preserves matching node-port allocations for LoadBalancer and
NodePort transitions, so no alternative allocation mechanism is needed.

### Report load-balancer status only for a LoadBalancer rendering

The address copied to Node status is derived from the desired type as well as the existing Service
status. This prevents an old LoadBalancer ingress address from surviving a switch to NodePort,
ClusterIP, or Headless.

### Keep exposure-mode documentation in Service Types

Remove the separate NodePort mode section and the duplicated None mode section from Exposure
Options. Rename that remaining section to describe its actual scope: applying exposure policy,
profile selection, and port selection. Put the full mode catalog, NodePort connection instructions,
and shared-range guidance in Service Types.

Retain short mode references elsewhere only where they explain how another field behaves; avoid
repeating the full mode list where a link suffices.

## Risks / Trade-offs

- [Users must look up a dynamically allocated port rather than use the device's natural port] →
  Provide a copy-ready Service lookup command in the NodePort section.
- [Large port sets exhaust a cluster-wide allocation range] → Document the budget, affected Service
  types, and explicit-port mitigation.
- [Moving existing NodePort text creates duplicate or stale instructions] → Check the heading
  structure, search for per-mode subsections, and validate documentation links after moving it.
