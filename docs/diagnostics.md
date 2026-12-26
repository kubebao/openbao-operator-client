# Diagnostics

`diagnose.Analyze` evaluates a typed `Capture` with a `Policy` and returns a `Report` of findings and coverage. It reads no
clock, network, environment, credentials, or product state. Identical evidence and policy produce the same report,
whatever the order of subjects, rules, or references. Empty findings do not mean health or complete coverage.

Consumers own severity mapping, rendering, first-seen times, history, and process exit codes.

## Check one requirement

`CheckCluster`, `CheckPolicy` and `CheckPolicyEstablished` return a `RequirementResult`. A `satisfied` result
requires positive evidence. An `unmet` result identifies a confirmed failure. An `incomplete` result names
the gap and can retain independent findings. A `blocked` result identifies a current policy hold. These checks
do not change the default `Analyze` rules or require workload reads.

Use `Retryable` only within a caller-supplied deadline. Pin the selected UID and generation across checks. Also
pin the latest digest for a backup check and the selected connection UID and generation for a policy check.
Stop if a pin changes. Collect a new sample after a pending observation. If only the reported comparison changes
between policy reads, the check stays incomplete and permits a retry. Findings retain their observation references
even when the next read lacks evidence. Never reuse an earlier successful read to fill a gap.

### Check a cluster

Pass one successfully collected cluster to `CheckCluster`.

- `RequireAvailable` requires the status and the `Available` condition to acknowledge the current generation.
  True satisfies the check. False fails it. A missing, stale or unknown observation leaves it incomplete.
- `RequireLatestBackupTested` requires a passing last completed restore test and the same valid digest as the latest
  reported backup. A failed result or different digest fails the check when both identities and the outcome are
  known. A different digest produces `KBAO-BACKUP-004`. Missing identity leaves the check incomplete even if the
  last test failed. Report an active test separately. This check establishes neither backup age nor recovery readiness.

### Check an applied policy

Use the `config.kubebao.org/v1alpha1` contract and one caller-selected namespace. Supply a positive `MaxAge` and
a `ReferenceTime` at or after the final read. For example, a 30-minute limit allows two missed 10-minute resyncs.

1. Read the selected policy with `ConfigPolicy`. For a single-resource report, call `InspectPolicy(policy, nil, options)`.
2. Before another GET, call `PolicyBinding(policy, connectionName)` with the caller's selection. Stop on any reason.
3. Use `ConfigConnection` to read only that named connection in the same namespace.
4. Read the same policy with `Request.ExpectedUID` set to the original UID.
5. Pass the three collections and observations as `ConfigInput.Policy`, `Connection` and `Confirm` to
   `CheckPolicy(input, connectionName, options)`. Preserve incomplete outcomes.

Use `CheckPolicyEstablished` with the same arguments to require verified enforcement. Both checks require a policy
that declares `driftPolicy` and reports `Retain`. Both reads must agree on the UIDs, generations, connection scope,
OpenBao cluster ID, namespace, policy path and mode. Require current status and Ready acknowledgements, fresh syncs,
and a consistent enforcement decision. A match also requires `Ready=True` with `Synced`, action `None` and empty
differing and unverified field lists. A missing comparison cannot explain why the operator omitted it.

| Reported decision | Result for a consistent pair of reads |
| --- | --- |
| `Observed` in Observe | A match satisfies only `CheckPolicy`. Enforcement remains unverified. |
| `Established` in Enforce | A verified match satisfies both checks and sets `Established` to true. |
| `Held` | A current hold returns `blocked` with `enforcement_held`, even on a match. Stop waiting. |
| `Pending` or `Checking` | Activation is incomplete. Check `Retryable` before reading again. |
| Absent, invalid or unsupported | Keep the available comparison and findings. Neither check can pass. |

For a current establishment, the selected choice must equal the pinned `initialSyncPolicy` (`RequireAbsent`,
`RequireMatch` or `Reconcile`). The original activation generation can precede the current generation.
`throughGeneration` must equal the current generation. Both samples must agree on the activation time,
activation generation and remote revision. A change to these facts stops the wait even if a stale sync or missing
comparison prevents verification. A single status or write acknowledgement cannot prove establishment.

For a staged activation, the review must cover the preceding generation and the selected action. The 30-minute
review window starts at `reviewStartedAt`. Increasing `MaxAge` cannot extend it. A persisted `Pending` after
an OpenBao comparison timeout or request failure can permit another pinned read. Keep the failure visible.
A denial, stalled reconciliation or changed review stops the wait. A direct first-generation `RequireAbsent`
decision can omit the review. The client never dispatches a policy write.

- In Observe, a confirmed `Create` or `Update` with `DriftDetected` returns `unmet` with `observe_drift` for
  `CheckPolicy`. For a verified Observe match or difference, `CheckPolicyEstablished` returns `incomplete` with
  `enforcement_not_requested`.
- In Enforce, a confirmed difference with `DriftAfterWrite` and a consistent establishment returns `unmet` with
  `drift_after_write`. A failed verification read leaves the resulting content unknown.
- A hold takes precedence over a difference. Preserve the observed action. An absent target does not request
  recreation. A hold can retain the earlier binding that triggered review.
- A changed identity ends the wait. Current failures take priority over missing or stale sync evidence.
  `Missing` retains independent gaps. Stale evidence cannot establish a match or a verified difference.

The result covers the applied generation only. Verify Git delivery, [adoption](compatibility.md#config-policy-adoption)
and workload access separately.

If the policy GETs report different failures under `KBAO-CONFIG-002` or different hold reasons under
`KBAO-CONFIG-007`, the earlier finding has subsubject `first-read`. The confirmation keeps its usual finding key.
For example, a verification denial does not erase an earlier difference after a write. The check remains incomplete.
A repeated problem produces one finding. Use the observation references to distinguish the two reads.

### Inspect configuration

`InspectPolicy` and `InspectConnection` report the declared mode, its source, generation acknowledgements,
freshness, findings and gaps. An omitted policy mode stays unknown. The connection default applies only to
the connection report. Inspect the reported `Enforcement` and `InitialSyncPolicy` on the projected policy.
Inspection alone cannot verify a guarded decision or grant permission to write.

`ObservationAge` measures the time from `lastSyncTime` to the supplied reference time. An unknown or inconsistent
timestamp has no age. A failed operation can retain an earlier sync time. That time alone cannot establish a match.
When reported, `readStartedAt` identifies the start of the comparison read. `lastWrite` preserves an acknowledged
write and its original binding. It cannot confirm a later match, establish the current binding or count writes.
A change to the receipt between otherwise matching policy reads requires a new pair of observations.

`Problem` exposes the operator's bounded source, stage and code when status and Ready acknowledge the current
generation. A Kubernetes collection denial describes the caller's read. A reported `OpenBao / Verify / Forbidden`
describes the operator's verification request. A generic request failure cannot establish denial. If the pause
annotation is absent and Ready still reports `Paused`, recovery remains unconfirmed.

| Finding | Reported evidence |
| --- | --- |
| `KBAO-CONFIG-001` | Connection unready. The condition alone cannot identify a credential failure. |
| `KBAO-CONFIG-002` | Policy reconciliation failed or the policy is unready. |
| `KBAO-CONFIG-003` | The operator reported policy drift. |
| `KBAO-CONFIG-004` | Reconciliation is paused. |
| `KBAO-CONFIG-005` | Kubernetes has started deletion. |
| `KBAO-CONFIG-006` | The policy requests deletion instead of retention. |
| `KBAO-CONFIG-007` | The operator reported a hold. Review the bounded reason in `status.enforcement`. |

For `PolicyDependents`, supply a separate unfiltered `ConfigPolicies` LIST in the selected connection's namespace.
Only a current policy status with the connection UID and generation can confirm the relationship. Name-only
candidates remain unverified. `Complete` describes LIST coverage. `Rejections` identifies excluded rows in that
scope without attributing them to the selected connection. A partial result cannot establish absence.

## Rules

`SupportedRules` returns the implemented rules below. Selecting an unknown ID returns `ErrUnknownRule`.
Selecting a reserved ID returns `ErrUnavailableRule`. Diagnostic behavior follows the client release; there is no
independent rule-set version or matching gate.

| Rule ID | Meaning | Subsubject |
| --- | --- | --- |
| `KBAO-CLUSTER-001` | `Available=False` for the current generation | None |
| `KBAO-CLUSTER-002` | `OpenBaoSealed=True` for the current generation | None |
| `KBAO-CLUSTER-003` | Fewer ready replicas than desired | None |
| `KBAO-WORKLOAD-001` | UID-associated StatefulSet readiness, or no associated StatefulSet | `ready`; `statefulset-population` |
| `KBAO-POD-001` | UID-associated Pod failure, readiness, or missing Pods | `phase`; `ready`; `pod-population` |
| `KBAO-RESTRICTION-001` | Pause, maintenance, restore hold, or break glass | Source field path |
| `KBAO-RESTORE-001` | UID-confirmed snapshot-restore progress or recovery concern | None |
| `KBAO-UPGRADE-001` | Recorded rolling-upgrade failure | None |
| `KBAO-BACKUP-001` | Consecutive backup failures | None |
| `KBAO-BACKUP-002` | Configured backup with no recorded success | None |
| `KBAO-BACKUP-003` | Backup completion age exceeds the policy limit | None |
| `KBAO-RESTORETEST-001` | Failed or blocked restore test | None |
| `KBAO-CONDITION-001` | Other recognized adverse condition | Condition type |
| `KBAO-CONTROLLER-001` | Recorded workload or administrative controller error | `workload`; `adminOps` |
| `KBAO-GENERATION-001` | Stale or inconsistent generation acknowledgement | None |

`KBAO-RECOVERY-001` (native recovery) and `KBAO-REPLICATION-001` (replica history conflict) are reserved IDs. The
supported operator contract has no public API for them, so they cannot produce findings.

## Inputs

A `Capture` holds normalized evidence, not raw resources. Consumers decode JSON and enforce input byte limits. `Analyze`
validates the current typed shapes and fails without partial findings or raw values.

Each `ClusterInput` declares:

- The full subject identity.
- The cluster read's `Collection`, and the projected `Observation` when the read produced one. A nil observation keeps
  coverage for a known subject whose read failed or was not requested.
- An optional `Verification` from a later target read.
- Optional `StatefulSets`, `Pods`, and `Restores` resource inputs. Nil means the scope was not requested.

Subject, scope, identity, API version, and verification must agree. A complete read must contain the
observation's read time and a positive candidate count. Duplicate subjects are rejected. Equal UIDs in different origins
are different subjects.

### Related resource inputs

Each `ResourceInput` keeps its LIST `Collection` and every admitted candidate before UID
filtering, including foreign resources. A complete input has exactly `Collection.Items` observations, and a valid empty
list is a non-nil empty slice. Scope, origin, namespace, resource, version, read times, and counts must agree.
Duplicate UIDs or names are rejected.

Restore reads use the cluster's group and version. Related reads happen after the cluster read and before the
final verification.

`Analyze` computes associations itself from owner references and reserved annotations, through the `evidence`
implementation. It accepts no caller-supplied association.

## Policy

`DefaultPolicy(reference)` selects all supported rules and sets these values:

| Field | Default | Constraint |
| --- | --- | --- |
| `MaxBackupAge` | 24 hours | Positive |
| `StartupGrace` | 1 minute | Zero or positive |
| `MaxEvidenceAge` | 5 minutes | Positive |
| `MaxSubjects` | 5,000 | Positive; counts clusters and all workload and restore candidates |
| `ReportHistoricalRestores` | `true` | |

Rules must be unique. A reference time before collection completion is invalid. The policy is part of the report.
Adapters validate the selected public API at the collection boundary. Diagnosis consumes normalized facts without an
adapter allowlist.

## Coverage

`Analyze` returns one coverage entry per cluster and rule. Each entry records the rule, subject, state, reasons, and the
primary collection outcome.

| State | Meaning |
| --- | --- |
| `excluded` | The policy did not select the rule |
| `not_requested` | The rule needs a scope that was not read |
| `not_applicable` | The evidence shows the rule does not apply, such as no backup configuration |
| `insufficient` | The evidence cannot support a complete evaluation |
| `evaluated` | The rule was fully evaluated; it can have no findings |

`Reasons` lists every insufficiency cause, sorted and deduplicated. `Reason` keeps the primary cause. Reasons include
`scope_incomplete`, `missing_observation`, `stale_evidence`, `missing_field`, `generation_unconfirmed`, `inconsistent_time`,
`target_unverified`, `association_unconfirmed`, and `scope_restricted`.

Findings can coexist with insufficient coverage. For example, a confirmed failed Pod still produces a finding when another
candidate is unconfirmed. Only a complete, valid, empty LIST confirms absence. `ResolveCoverage` derives a coverage state
from selection, requested scope, applicability, and collection validity, for consumers that run their own checks.

### Evidence that cannot support current findings

- Observations read outside the current collection interval or older than `MaxEvidenceAge`.
- A subject whose read reports `deleted` or `replaced`.
- Related-resource findings without `verified` target verification that matches the original reference and generation.

Fresh observations admitted before a later read failure can still support findings, with insufficient coverage. A
consumer can keep earlier findings as last known without treating them as newly confirmed.

## Findings

A finding key is the JSON string array `(rule, origin, group, kind, namespace, name, UID, subsubject)`. Severity, text,
timestamps, policy, and resource versions do not change identity. Findings sort by severity descending, then by key.
References sort by identity, field, API version, resource version, and read time. `CanonicalFindings` copies references
and rejects duplicate keys.

Severities are `info`, `warning`, `error`, and `critical`. Summaries are library-authored text. Provider messages, reasons,
hold values, and instructions never appear in findings.

## Rule behavior

### Cluster conditions

- **Availability** (`KBAO-CLUSTER-001`) needs current resource acknowledgement and current acknowledgement of the
  `Available` condition itself. `Available=False` is a warning. An unconfirmed generation or `Unknown` status is
  insufficient.
- **Sealing** (`KBAO-CLUSTER-002`) needs a current `OpenBaoSealed` condition and a known pause state.
  `OpenBaoSealed=True` is critical. Pause suppresses the finding.
- **Recognized conditions** (`KBAO-CONDITION-001`) cover a fixed list of conditions and polarities. `Degraded=True` and
  `TLSReady=False` are examples of adverse states, which are warnings. The summary names the condition type and status,
  such as `TLSReady=False`; reasons stay out of findings. Each condition needs its own current acknowledgement. Unknown
  names are ignored. `Available` and `OpenBaoSealed` use only their own rules.
  - `ReadReplicaStorageConfigured`, `ReadReplicasReady`, `ReadServingAvailable`, and `ReadReplicasAutopilotHealthy`
    apply only to a configured read-replica pool. An absent or null `spec.readReplicas`, or zero desired read replicas,
    excludes them. A positive desired count includes them. When the spec does not decide, the operator's
    `NoReadReplicasConfigured` reason excludes the condition.
  - `EtcdEncryptionWarning=True` is `info`. The operator reports it because it cannot inspect the API server's
    encryption configuration, not because encryption is known to be disabled.
- **Generation** (`KBAO-GENERATION-001`) warns on stale or inconsistent acknowledgement, with separate text. A missing or
  zero acknowledgement is insufficient, not a finding.

A malformed transition time, or one after the read time, makes coverage insufficient but keeps a confirmed finding. A
missing transition time does not block evaluation.

### Readiness

**Replica readiness** (`KBAO-CLUSTER-003`) needs current resource acknowledgement, known desired and ready counts, known
pause state, and a creation time at or before the read. These suppress the finding: pause, being within `StartupGrace`
of creation, zero desired replicas, or enough ready replicas. An age equal to the grace period is outside it. Zero ready
replicas is critical; any other shortfall is a warning.

### Restrictions and controller errors

- **Restrictions** (`KBAO-RESTRICTION-001`) report pause, maintenance, and a reported restore hold as `info`, and active
  break glass as `warning`. Each uses its source field as the subsubject. An unknown or invalid flag makes coverage
  insufficient and keeps the other restrictions. Absent or null objects produce no report. A hold proves no restore
  ownership, and maintenance propagation to workloads is not verified.
- **Controller errors** (`KBAO-CONTROLLER-001`) warn on a reported reason in `status.workload.lastError` or
  `status.adminOps.lastError`. The finding describes a recorded error, not an active failure. A missing or malformed
  reason is insufficient. An invalid or future error time makes coverage insufficient and keeps the finding.

### Backups

All backup rules need reported backup configuration, reported backup status, and a reported or implied failure count.
Absent configuration is `not_applicable`. Missing or invalid values are insufficient. The adapter implies a zero count only
when the recorded success is at or after the last attempt; see [semantics](semantics.md#omission-rules).

A positive failure count takes precedence. It makes the other two rules `evaluated` with reason
`higher_priority_backup_signal` and no finding, even when the policy excludes `KBAO-BACKUP-001`.

- **Failures** (`KBAO-BACKUP-001`) warn on a positive consecutive-failure count.
- **No recorded success** (`KBAO-BACKUP-002`) warns when the failure count is zero and no success time is recorded. It
  describes the observed record; it does not prove that no backup ever succeeded.
- **Age** (`KBAO-BACKUP-003`) warns when the time since the last success exceeds `MaxBackupAge`. An age equal to the limit
  is within it. Without a recorded success time, this rule is insufficient. Completion age is not a measured recovery point objective.

A malformed success or failure time, or one after the read time, is insufficient.

### Upgrades and restore tests

- **Upgrade failure** (`KBAO-UPGRADE-001`) warns when `status.upgrade.failure` has a reported reason. It does not claim an
  active failure. Blue/green phases and job-failure counts are observations only.
- **Restore test** (`KBAO-RESTORETEST-001`) evaluates in this order:
  1. A current `Passed=False` condition with a reason other than `Failed` is a warning. The condition needs its own
     current acknowledgement.
  2. An active reservation suppresses an earlier failed result.
  3. Otherwise a last result of `Failed` is a warning that covers only that snapshot and disposable target.

  Missing or invalid active state, outcome, or times are insufficient. A missing outcome never becomes `Failed`. No
  finding establishes recovery readiness.

### Compare the latest backup with the last completed restore test

`diagnose.CompareSnapshotDigests` compares the latest backup digest with the expected digest recorded for the last
completed restore test. Two reported, canonical SHA-256 digests give `same` or `different`. Otherwise the result is
`unknown`. Compare digests from the same cluster observation. Read the completed outcome and active reservation
separately. A failed test can target the latest snapshot, and a passing test can target a different snapshot.

### Workloads and Pods

Workload and Pod rules need a confirmed association chain and `verified` target verification. Each rule has one coverage
entry under the cluster, with its primary LIST outcome. Pod coverage also depends on the StatefulSet read.

- **StatefulSet readiness** (`KBAO-WORKLOAD-001`) warns under the StatefulSet when ready replicas are below desired. It
  needs current acknowledgement, known counts, and no deletion timestamp. When a complete scope has no confirmed
  StatefulSet and the cluster's desired replicas are positive, it warns under the cluster with `statefulset-population`.
- **Pod phase** (`KBAO-POD-001`, `phase`) is an error for a `Failed` Pod.
- **Pod readiness** (`ready`) is a warning for current `Ready=False` when the phase is not `Failed`. It uses the Pod's
  generation and the condition's own acknowledgement. A missing or `Unknown` `Ready` condition is insufficient with
  `missing_field`, and an unacknowledged one with `generation_unconfirmed`. Waiting containers add references without copying reasons.
- **Pod population** (`pod-population`) warns under a StatefulSet when it has fewer non-terminating confirmed Pods than
  desired replicas. It needs both scopes complete, all associations resolved, fresh observations, and a verified target.

Pods excluded from StatefulSet membership, such as backup Job Pods, and foreign Pods do not affect counts or coverage.
Deleting workloads are skipped. An invalid or future deletion time is insufficient.

Population and absence findings need an unfiltered namespace LIST or the selector `openbao.org/cluster=<cluster-name>`.
Any other selector keeps individual findings but makes coverage insufficient with `scope_restricted`. No rule adds reads
or broadens a selector.

### Snapshot restores

`KBAO-RESTORE-001` needs verified target verification and a UID-confirmed request under the same supported API group and
version. It evaluates every confirmed request; display selection is separate.

A uniquely held request with phase and execution stage `Unknown` is informational during confirmed disposable retention. This requires complete,
unfiltered reads, a UID-confirmed target, reported lifecycle `Disposable`, a positive retention period, terminal result
`Succeeded`, and a valid reported application time. The analysis reference time must precede the application time plus
retention. Cleanup must be absent or `Pending`; a managed restart or administrator disposition prevents this exception.
Failed, invalid, missing, conflicting, or expired evidence keeps the conservative recovery finding. This exception
reports the operator's application and retention record; it does not establish end-to-end recovery.

A reported `openbao.org/restore-hold` matches a request UID, or the request's recorded operation ID, only after UID
confirmation. More than one matching request makes the hold ambiguous and coverage insufficient. No request is chosen by
age or order.

| Condition | Severity |
| --- | --- |
| The held request reports confirmed disposable retention within its configured period | `info` |
| Another held request reports phase `Unknown` or `Failed`, stage `Unknown`, failed execution receipt, or cleanup `Failed` | `error` |
| An unheld request reports the same, and `ReportHistoricalRestores` is `true` | `warning` |
| The request reports phase `Pending`, `Validating`, or `Running` | `info` |

The subject is the request. A missing or malformed phase is insufficient and is never inferred from age. Submission
claims, applied targets, dispositions, and restart completion do not stand in for a phase. Producer times are checked
against the request's own read time. A restore selector, an unmatched hold, or a denied read leaves coverage
insufficient. A reported failed execution receipt remains adverse even when the phase says `Completed`. `Completed` and empty findings do not prove end-to-end recovery.

## Example

`go run ./examples/diagnose` projects a synthetic cluster and prints `2 findings, 15 coverage entries`.
