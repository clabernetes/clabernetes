---
title: Differences from containerlab
description: Intentional semantic differences between a containerlab host and the direct Kubernetes runtime.
icon: GitCompareArrows
---

c9s consumes unmodified kind behavior from containerlab 0.83.0, but a Kubernetes cluster is
not a Docker host. The differences below are deliberate: each one preserves the *lab*
semantics while replacing a Docker-host mechanism with its Kubernetes-native equivalent.
Everything else that cannot be represented fails at compile or planning time with a clear
diagnostic. Nothing is silently dropped.

## Networking

- **Internal namespace holders share the Pod network namespace.** Containerlab's SR Linux
  holder container and its application are both planned into the same Pod, with the application
  kept as the primary and readiness container. Planning does not create containerlab's host-side
  `/run/netns` symlink for the holder: that Docker discovery link is redundant when every
  application shares one Pod namespace. During live endpoint work, holder observations use the
  accepted plan's namespace relationship.
- **Link endpoint addresses are kind-configured cold state.** Brief link-level `ipv4`/`ipv6`
  arrays and structured veth-endpoint fields compile onto the direct Link endpoints. Imported kinds
  consume them exactly as their containerlab implementations do; c9s does not assign data-link
  addresses generically with netlink. Adding, changing, or removing an address on a realized Node
  recreates that Node instead of applying a Live connectivity revision. The unchanged peer is not
  independently recreated, and ordinary persistence protections continue to decide whether saved
  device configuration or newly planned startup content wins. Use the existing
  `enforce-startup-config` or device-state reset controls when saved state must be replaced.
- **Cross-node wires are sidecar-realized.** The transport is an implementation detail: each
  endpoint feeds a sidecar-to-sidecar wire keyed by the Link's allocated wire id, which
  carries any link MTU without underlay coordination and propagates carrier state between the
  ends. The
  device always sees a plain veth; wire semantics (L2 point-to-point, MTU intent, carrier on
  peer loss, live rewires, cleanup) are preserved.
- **The management network keeps containerlab semantics.** There is no Docker management
  bridge, but every node still gets a controller-allocated management address on a shared
  management subnet spanning the whole topology. Peers are reachable by management address
  device-to-device, and the gateway answers Pod-locally. Docker-only `mgmt` fields
  (`network`, `bridge`, `mtu`, `external-access`, `skip-when-unused`, `driver-opts`,
  `driver`, `ipam`, `macvlan-parent`, `macvlan-mode`, `macvlan-aux`, `tailscale`) are
  accepted and ignored with a warning; the address-policy fields keep their meaning for the
  management overlay. Multiple management networks (`mgmt` as a list) are not supported yet:
  a single network is carried as-is, and more than one declaration fails compilation; a
  per-network management plan is planned for a later release. Node `mgmt-net` selections are
  accepted and ignored for the same reason.
- **Management neighbors are resolved on demand.** The kernel queues the first packet while
  the sidecar installs the peer directory's authorized address and tunnel mapping. Idle peers
  consume no IPv4 neighbor or forwarding entries, and unknown destinations are not flooded.
  Contacted peers retain their entries until they leave the directory; communicating with
  every peer can still produce all-to-all state. IPv6 gateway proxy entries continue to track
  every IPv6 peer.
- **Management overlay is enabled by default.** Set `spec.disableManagement: true` on a Topology, or
  `spec.mgmt.disabled: true` on a NodeProfile, to omit management address allocation and the
  management mesh. Omit explicit `mgmt-ipv4` and `mgmt-ipv6` node addresses when using this
  option. Kubernetes Pod networking and declared data links remain active; management-subnet
  addresses and management peer names are unavailable. Devices that require a configured
  management interface may need the overlay enabled.
- **Exposure is a Service, not a host port.** `ports` entries are destination ports only; the
  host half of Docker-style `host:container` pinning is dropped with a warning because it only
  ever described the local Docker host. Reachability comes from per-node Services
  (LoadBalancer by default).
- **`aliases` become Services.** Each declared network alias is realized as an extra
  same-namespace headless Service selecting the node's Pod, so lab members resolve the alias
  exactly like the node's own name.
- **`mgmt-net` and `macvlan` endpoints are rejected.** They require host networking a cluster
  does not provide. Host Links (`host:<interface>`) are supported through the node-local
  connectivity sidecar, which places the worker-side veth end through a read-only worker
  namespace handle; the pair dies with the Pod, leaving no worker residue.
- **Link impairments are declarative and live.** An endpoint's `netem` (`delay`, `jitter`,
  `loss`, `rate`, `corruption`) compiles onto the Link and the connectivity sidecar programs it,
  re-asserting it while the Pod runs; a changed impairment is applied without a restart. On a
  cross-Pod Link it sits on the receiving sidecar's wire leg rather than on the sending device's
  interface, so it also impairs devices such as SR-SIM without a `veth-stitch` link. Unlike
  containerlab, which programs the delay in 64 bits, c9s caps the delay at `4m` because its
  netlink library programs it in 32-bit kernel ticks. A host endpoint cannot be impaired;
  impair the node endpoint instead.
- **Rewiring through a Topology replaces the Link object.** Compiled Link names encode both
  endpoints, so changing either endpoint's interface in the definition deletes the old Link and
  creates a new one: the former endpoints are removed and recreated *on both sides*, exactly
  like deleting and re-adding the wire. Editing a Link custom resource in place keeps its
  identity, and only the endpoint you changed is touched; the peer keeps its interface. Either
  way, the lifecycle action follows each kind's declared link-apply mode. Runtime state a
  device applied to a recreated interface (most visibly a linux-kind `exec` address) does not
  survive the recreation, matching a containerlab redeploy of that wire.

## Naming and metadata

- **Node names are Kubernetes object names.** Kubernetes only takes lowercase DNS labels, so a
  node name it cannot carry is sanitized: the name is lower-cased, every other character becomes
  `-`, a name starting with a digit is prefixed with `clab-`, and a name longer than 63
  characters is truncated and suffixed with a hash. `R1` becomes `r1`, `PE_1` becomes `pe-1`. The
  Node carries the name the definition used in the `c9s.run/originalNodeName` label, so tooling
  that only holds the clab file can select Nodes with `kubectl` without reproducing the
  sanitizer. Every reference follows the node: links, `network-mode: container:<node>`, and the
  node-keyed policy on the Topology (`filesFromConfigMap`, `filesFromSecret`, `filesFromURL`,
  `resources`, `statusProbes`) are still written with the name the definition uses. Two node
  names that differ only in something Kubernetes cannot carry (`R1` and `r1`) would become one
  object, and that fails compilation. The namespace is the topology boundary.
- **`labels` become Kubernetes labels** on the emitted Node, its Deployment, and Pods
  (selectable with `kubectl`) instead of Docker container labels. Labels Kubernetes would
  reject fail compilation. The labels the compiler sets on the Node (`c9s.run/app`,
  `c9s.run/name`, `c9s.run/topologyOwner`, `c9s.run/topologyKind`, `c9s.run/topologyNode`, and
  `c9s.run/topologyGroup` on Nodes that carry a group) keep their compiler-assigned values, so a
  topology value cannot shadow them; every other `c9s.run/` label rides along as written. The
  spawned workload keeps `app.kubernetes.io/name` set to the Node's object name. Pods carry
  `c9s.run/topologyNode` and `c9s.run/originalNodeName` but no other `c9s.run/` label.
- **A group Kubernetes cannot carry as a label value gets no `c9s.run/topologyGroup` label.**
  containerlab accepts any string as a group, for example a comma-separated list of groups. The
  Node keeps such a group in its spec, so `containerlab inspect` still shows it, and the compile
  reports a warning instead of failing. A `c9s.run/topologyGroup` value in the node's `labels` is
  dropped as well, and the warning says so.

## Lifecycle

- **Device Pods prefer an even spread across workers.** c9s counts direct device Pods across
  their namespace, including devices in separate Deployments. This is a soft scheduling
  preference; node selectors, affinity, taints, and available resources still determine where
  a Pod can run, and a single-worker cluster remains supported.
- **Containers restart with their Pod.** `restart-policy` accepts `always` and
  `unless-stopped`; Docker's `no` and `on-failure` cannot exist in a shared Pod and are
  rejected at compile time.
- **A failing `exec` command does not stop the node.** The topology's `exec` list runs as a
  Kubernetes PostStart hook, and a failed hook would take the container down; a command that
  fails is instead reported on the node's container log and the remaining commands still run,
  which is what containerlab does. Commands a kind's own deployment records stay fail-closed.
- **Stop, start, and restart are Node operations.** `containerlab stop`, `start`, and
  `restart` of single nodes map to the Node's `spec.runState` and the
  `c9s.run/restart-requested` annotation. A stopped node keeps its Node, Services, links, and
  persistent state, and the rest of the lab keeps reconciling, see
  [Stopping, starting, and restarting a Node](/docs/guides/lab-operations#stopping-starting-and-restarting-a-node).
- **`stages` are rejected.** Multi-node boot orchestration gates the nodes of one lab against
  each other on a single host; direct device Pods start independently. `startup-delay` is
  honored per node.
- **Docker runtime selection has no meaning.** `runtime`, `auto-remove`, `pid-mode`,
  `cgroupns-mode`, and `cpu-set` are rejected with diagnostics stating why; the cluster's
  container runtime runs every device container, and `cpu`/`memory` become ordinary Kubernetes
  container limits.
- **`credentials` bytes are rejected.** Secret material belongs in referenced Kubernetes
  Secrets; imported kind default credentials still apply.

## Files and images

- **No arbitrary host binds.** Files come from ConfigMaps, Secrets, digest-pinned URLs, generated
  artifacts, and PVC-backed persistence; the preparation init container stages and
  digest-verifies everything before the device starts. Arbitrary host paths are rejected.
- **Staged content is fixed at plan time.** containerlab generates a node's files on the host
  right before it creates the container, so the same topology can render differently on a machine
  whose environment changed. c9s generates them during planning, persists the bytes as digest-named
  objects owned by the Node, and stages exactly those bytes in the Pod: preparation re-runs no
  imported code, and a file whose digest differs from the plan is rejected or preserved rather than
  silently regenerated. Live lifecycle hooks still reconstruct imported state in scratch space;
  that construction cannot replace staged or device-saved files. Generated content, including
  extended attributes, is limited to 512 KiB per artifact and 4 MiB per plan. Larger generated
  outputs would require an artifact store beyond Kubernetes objects. Each distinct content and
  extended-attribute identity uses an immutable object owned by its Node; equal artifacts within
  that Node can share an object, but different Nodes do not. Generated content currently uses
  Secrets. For example, 200 Nodes with three distinct artifacts each require 600 artifact Secrets,
  in addition to other control-plane objects. Byte limits and garbage collection do not remove
  the API, watch/cache, and etcd costs of that object count. Superseded artifacts are collected
  after the accepted workload stops referencing them. A Node that becomes a grouped secondary
  also loses its former standalone plan artifacts, while independently owned group resources
  and artifacts owned by other Nodes remain intact.
- **Runtime binaries use a bounded worker cache.** The preparation container alone mounts
  `/var/lib/clabernetes/runtime-binary-cache`, which retains four content-verified binary
  versions (at most 256 MiB each). When this cache and the Pod's storage share a filesystem
  supporting reflinks, preparation creates an independent copy-on-write binary instead of
  writing the same executable into every Pod. Application containers receive only their own
  read-only file, with their own file metadata and SELinux label. Unsupported filesystems use
  ordinary copies and therefore still need disk space for one runtime binary per Pod.
- **The kubelet pulls images.** Pull policy and pull Secrets are Kubernetes-native; there is
  no image import, pull-through, or per-lab insecure-registry setting. c9s reads only registry
  metadata and fails readiness if the running image diverges from the planned digest.
- **`config.vars` feeds `startup-config` templates.** Nested values are available to the imported
  containerlab startup renderer, including CLI-format configuration applied after boot. Variables
  alone do not independently configure a Node; declare a startup-config template that consumes
  them.
- **`env-files` is rejected.** Environment variables go in `env`.
