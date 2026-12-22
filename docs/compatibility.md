# Compatibility

## Kubernetes

The client supports Kubernetes 1.34 and later. Pod readiness evaluation needs the kubelet to report `observedGeneration`
on Pod conditions. `PodObservedGenerationTracking` does that and is enabled by default from 1.34. If it is disabled, Pod
readiness coverage is `insufficient` with `generation_unconfirmed`. A `Failed` phase still produces a finding.

## Release compatibility

The Go API and diagnostic semantics can change between `v0` releases. Consumers update to a qualified client commit
together. The client does not guarantee compatibility for earlier evidence JSON or diagnostic policy. Consumer database
formats and user data are separate responsibilities; changing the client does not authorize resetting them.

## Adapter selection

| Contract | Source | Validation |
| --- | --- | --- |
| `openbao.org/v1alpha1` | Operator commit `9671c30623d609f948cf073e167f376de4ea9a85` | Source inspected; unit and fixture tests; local controls and restore observation integration with `0.6.1` |
| `openbao.org/v1alpha1/unqualified` | Reported fields without omission rules or restore UID bindings | Unit and fixture tests |
| `kubebao.org/v1alpha1` | Operator `0.7.0-rc.1`, source `7b9bbf8b1a2aa3a62e2235607073df3e912643b5` | Source inspected; unit and fixture tests; controls at `22894cdc`, restores at `587dd163`, restart at `0.7.0-rc.1`, and one-voter consumer checks on released `0.7.0` |
| `kubebao.org/v1alpha1/unqualified` | Reported native fields without omission rules or restore UID bindings | Unit and fixture tests |
| `config.kubebao.org/v1alpha1` | `OpenBaoPolicy` and namespaced `OpenBaoConnection` | Producer fixtures and bounded GET and LIST tests |
| `apps/v1` | Kubernetes API declarations `v0.37.2`; operator workload metadata at `9671c306` | Source inspected; unit and fixture tests; local operator integration |
| `v1` | Kubernetes API declarations `v0.37.2`; operator workload metadata at `9671c306` | Source inspected; unit and fixture tests; local operator integration |

Validation levels mean:

- **Unit and fixture tests**: synthetic input. They do not cover API-server defaulting, admission, RBAC, or reconciliation.
- **Kubernetes field check**: real kubelet and Job controller fields on Kubernetes 1.34.11. This does not cover the
  operator.
- **Local observation integration**: the console and CLI ran against operator `0.6.1` on Kubernetes 1.36.1 in an isolated
  cluster. This covered cluster GET and LIST, UID-associated StatefulSet and Pod observations, empty restore LISTs,
  target verification, denied reads, healthy selected diagnostics, and status-watch interruption. A completed Job Pod
  with the cluster label was excluded from StatefulSet membership. This covers observation field behavior. It does not
  qualify control submission, maintenance propagation assessment, nonempty restores, or every rule.
- **Local operator integration**: the library ran against released operator `0.6.1` (source
  `5b5470714cfa2ff4372634e229c77b55be8f65b3`) and the native candidate `22894cdc` in separate disposable Kind clusters.
  Both used Kubernetes 1.36.1, Linux/arm64, OpenBao 2.7.2, the Development profile, self-initialization, and enabled
  admission policies. Each environment covered one voter, one voter plus one read replica, a configured zero read pool,
  and an initialized revisioned blue/green voter pool with reported `Idle` state. This qualifies the control and workload
  observations listed below for these fixtures. It does not qualify another operator build, a completed upgrade, HA,
  production operation, or control behavior on Kubernetes 1.34.

These environment checks establish public API field and control behavior. They do not qualify every later client
commit. Releases require both consumers to be qualified against the exact candidate. Package compilation, fixtures,
and API discovery do not establish compatibility with an installed operator.

## Config policy adoption

For a check of the applied policy without an export, use [CheckPolicy](diagnostics.md#check-an-applied-policy).
Adoption also requires a complete export and matching source identity. The policy must declare its mode and
report `Retain`. The client never infers policy mode from the connection. Legacy comparisons remain inspectable.
A missing guarded decision cannot satisfy a check.

The `config.kubebao.org/v1alpha1` endpoint alone cannot identify a compatible installation. Use a matched schema
and controller on a fresh installation. An older CRD can discard the initial choice. A legacy controller can
write despite a new schema. Before a private migration, stop delivery and all legacy writers, withdraw write
access and drain outstanding requests. Verify that the schema preserves the guard and that a compatible controller
can observe the target before allowing enforcement. Rolling back to a legacy writer is unsafe.

`adapter.ProjectConfigInventory` reads `config.kubebao.org/export/v1alpha1` JSON for a single policy. Check
`diagnose.SelectConfigPolicy` before collection. A nonempty reason means the export cannot select a policy.
Use `adapter.ConfigV1Alpha1` for named `collect.Client.ConfigPolicy` and `collect.Client.ConfigConnection` GETs.
Check `diagnose.PolicyBinding` against the connection selected by the inventory before reading that connection.
Read the policy again with the first UID in `Request.ExpectedUID`. These reads require no lifecycle resources.
For an expired export, collect a fresh inventory into a separate directory. Compare its source, connection and
mapping with the reviewed selection. Keep the edited Git manifests intact.

`diagnose.AssessConfig` checks the inventory and the three reads in order. Supply a reference time, a positive
maximum age and, for verification, an expected drift policy. The assessment binds the applied policy to its UID,
generation, namespaced connection, OpenBao cluster ID, namespace and canonical ACL path. Both resources need current
status and `Ready` generations and recent `lastSyncTime` values. Both policy reads must support the same action
and effective mode. A resync can advance the sync time. If the time regresses or the reads disagree, collect
again. Condition messages and transition times do not establish a comparison.

Only `matching` confirms a current comparison without a predicted write. `changes` reports a verified difference.
In Observe, a match confirms an observation only. In Enforce, a match requires current establishment and sets
`ConfigAssessment.Established` to true. A blocked, unverified or unknown result cannot verify adoption.
The assessment does not establish an atomic snapshot, continuity across calls, external writer retirement,
workload access or a remote write count. Fixture tests do not qualify an installed config operator or a lifecycle
operator release.

## Restore observations

Local restore observation integration covers the public fields used for nonempty restore lists:

- Native operator edge commit `587dd16386bc5a234520e22eec1bbedb904fa6dd`, Kubernetes `1.36.1+k3s1`, Linux/amd64, and
  OpenBao `2.7.2` in the migrated demo. Reads cover an existing-target `Unknown` request bound to the current migrated
  cluster UID, and a fresh single-voter disposable target. A successful executor and reported application remain
  `Unknown` during retention; diagnosis reports informational cleanup retention only with the required evidence.
  A short-retention request reaches `Completed` after the original target, PVC, and Job disappear. Its retained receipt
  does not support current findings for the absent target.
- Released legacy operator `0.6.1`, Kubernetes `1.36.1`, Linux/arm64, OpenBao `2.7.2`, and a one-voter Development fixture
  in an isolated Kind cluster. The harness takes a real RustFS-backed snapshot, changes a sample value, restores that
  snapshot into its original fixture, and verifies the restored value. The operator retains `Unknown` and its hold;
  diagnosis retains the recovery concern. No automatic retry or recovery acknowledgement is performed.

The observer uses public projections, complete bounded reads, UID association, and target verification. Fixture setup,
snapshot submission, sample-data access, and cleanup belong to the test harness. Synthetic cases cover malformed or
missing receipts, failed cleanup, ambiguous or conflicting identity, incomplete reads, and API-group isolation. They do
not establish runtime coverage for those failure modes. Exact image, CRD, source, and command identities belong in the
qualification pull request.

Native application evidence is the operator's recorded identity, version, and health observation. The separate sample
value check applies to the legacy fixture. This qualification does not establish HA, production recovery, application
logins, external fencing, or general backup/restore execution APIs in the shared client.

## Cluster controls

The `operations` package prepares and submits pause/resume and maintenance requests under either inspected source
contract. It supports one JSON Patch request and optional server dry-run. Local operator integration covers server
dry-run without persistence, RBAC denial, pre-transport cancellation, failed UID/resource-version/generation patch tests,
and a discarded response after one accepted PATCH. A later read confirms the requested state after the unknown outcome;
the client does not resubmit. A wrong-UID patch test does not qualify an actual delete-and-recreate replacement.
Server dry-run acceptance does not prove that a later request will be accepted.

The client release defines the current typed model. It has no independent evidence schema or rule-set counter and no
reader for earlier serialized models. Consumers pin the client and own stored-format rejection. Existing public tags
remain immutable.

Maintenance propagation assessment covers one stable voter pool and a configured read-replica pool, including a
zero-replica pool. A settled blue/green deployment needs a valid `Idle` phase and consistent stable-revision evidence.
Active blue/green transitions remain insufficient. Local operator integration verifies pause/resume acknowledgement on
the voter-only fixture and maintenance enable/disable propagation on all four topologies, including the revisioned initial blue/green pool.
It does not execute a blue/green upgrade or qualify active transitions. Unit and fixture tests cover unsupported and
incomplete observations.

The native contract preserves the operator's `openbao.org/*` metadata keys. Consumers select a contract at the read boundary.

The CLI and Console independently pinned client `3b709681b952` for checks against released operator `0.7.0` on
Kind Kubernetes 1.36.1, Linux/arm64, with OpenBao 2.7.2. The fixture used one Development voter, `RollingUpdate`,
self-initialization, and enabled admission policies. The CLI covered discovery, list, status, diagnosis, bundle replay,
pause/resume acknowledgement, maintenance propagation, and a dry-run and observed restart with Pod UID replacement.
The Console covered namespace cluster and empty restore lists, target verification, named controller observation, and
the reported profile findings. Other topologies and nonempty restores retain their separate baselines.

Backup, upgrade, restore, recovery acknowledgements, scaling, and general configuration writes are not exposed through
this package.

## Rolling restart

The client prepares and submits a guarded `spec.runtime.restartAt` change and assesses current rollout convergence.
Support is limited to reported requested and accepted `RollingUpdate` strategies and stable voter/read-replica pools.
Blue/Green and `OnDelete` workflows are unsupported. Preparation requires complete restriction and strategy evidence;
an API-group match alone does not establish support.

The inspected restart implementation is operator `0.7.0-rc.1`, source
`7b9bbf8b1a2aa3a62e2235607073df3e912643b5`, using the native `kubebao.org` API. The release is a prerelease. Legacy API
projection and synthetic cases do not qualify a legacy operator release for restart. See
[restart assessment](operations.md#rolling-restart) for required rollout evidence and the distinction between convergence
and historical Pod replacement.

Local runtime qualification uses the released `0.7.0-rc.1` chart and digest-pinned images on Kubernetes `1.36.1`,
Linux/arm64, and OpenBao `2.7.2` in one disposable Kind node. Initialized Development fixtures cover one voter, three
voters with one steady read replica, and one voter with a configured zero read pool. Each rolling fixture reaches
observed convergence and replaces all original UID-owned Pods. A separate initialized Blue/Green fixture is refused
before transport.

The same run verifies server dry-run without persistence, RBAC denial, cancellation before transport, and failed UID,
resource-version, and generation patch tests. One accepted voter PATCH has its response discarded; subsequent reads
establish convergence under the same marker without retrying the mutation. This covers runtime replacement and
convergence for these native fixtures. Partitioned updates, positive minimum-ready durations, incomplete reads,
identity conflicts, and most other failure branches remain unit and synthetic coverage.

This does not qualify a legacy operator release, Blue/Green restart execution, another Kubernetes version or platform,
fault-domain availability, serving health, Raft quorum safety, or production operation. No existing operational
environment is part of this qualification. Exact release, image, chart, CRD, client, and consumer identities belong in
the qualification pull request.

## Unsupported

The supported operator contract has no public API for native recovery (`OpenBaoRecovery`) or remote replication. The
adapter rejects the `OpenBaoRecovery` kind, and the reserved rules `KBAO-RECOVERY-001` and `KBAO-REPLICATION-001` produce
no findings.

## Consumer read scopes

The library never broadens a consumer's reads. Each consumer declares these scopes:

| Consumer | Reads |
| --- | --- |
| Console | Namespace LISTs of clusters and snapshot restores in enrolled namespaces, then a cluster LIST for target verification. Named GETs of enrolled controller Deployments. No Pod reads and no named cluster GETs. |
| CLI `status` | Discovery and one named cluster GET. Polling stays bound to the selected group and UID. |
| CLI `doctor` | `status`, plus StatefulSet and Pod LISTs with `openbao.org/cluster=<name>`, an unfiltered restore LIST, and a final cluster GET for target verification. |
