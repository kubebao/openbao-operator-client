package diagnose

import (
	"slices"
	"time"

	"github.com/kubebao/openbao-operator-client/evidence"
)

// ConfigInput records a policy GET, a connection GET and a final policy GET.
// Only AssessConfig uses Inventory.
type ConfigInput struct {
	Inventory  evidence.ConfigInventory
	Policy     ResourceInput[evidence.ConfigPolicy]
	Connection ResourceInput[evidence.ConfigConnection]
	Confirm    ResourceInput[evidence.ConfigPolicy]
}

// ConfigOptions bounds producer age and optionally requires one specific adoption mode.
type ConfigOptions struct {
	ReferenceTime time.Time
	MaxAge        time.Duration
	ExpectedMode  evidence.DriftPolicy
}

// ConfigState describes the selected policy's comparison and its coverage.
type ConfigState string

const (
	// ConfigMatching means the current, verified comparison reports no pending write.
	ConfigMatching ConfigState = "matching"
	// ConfigChanges means the operator predicts a Create or Update.
	ConfigChanges ConfigState = "changes"
	// ConfigBlocked means a known constraint prevents adoption.
	ConfigBlocked ConfigState = "blocked"
	// ConfigUnverified means an input could still require a write.
	ConfigUnverified ConfigState = "unverified"
	// ConfigUnknown means the available evidence cannot establish the comparison.
	ConfigUnknown ConfigState = "unknown"
)

// ConfigAssessment describes an observed policy. Only matching establishes a current no-write comparison.
type ConfigAssessment struct {
	State  ConfigState `json:"state"`
	Reason string      `json:"reason"`
}

// SelectConfigPolicy checks coverage and age before collection. A nonempty reason
// prevents selection. The mapping alone cannot establish a policy comparison.
func SelectConfigPolicy(inventory evidence.ConfigInventory, options ConfigOptions) (evidence.PolicyMapping, string) {
	item, ok := inventory.SelectedPolicy()
	if !ok {
		return evidence.PolicyMapping{}, "inventory_incomplete"
	}
	if options.MaxAge <= 0 || inventory.ExportedAt.After(options.ReferenceTime) {
		return evidence.PolicyMapping{}, "inventory_time_inconsistent"
	}
	if options.ReferenceTime.Sub(inventory.ExportedAt) > options.MaxAge {
		return evidence.PolicyMapping{}, "inventory_stale"
	}
	return item, ""
}

// AssessConfig evaluates one applied policy without reading OpenBao, predicting Git edits or inferring writer ownership.
func AssessConfig(input ConfigInput, options ConfigOptions) ConfigAssessment {
	item, reason := SelectConfigPolicy(input.Inventory, options)
	if reason != "" {
		return ConfigAssessment{ConfigUnknown, reason}
	}
	target := configTarget{
		policy: item, connectionName: input.Inventory.ConnectionName,
		openBaoNamespace: input.Inventory.OpenBaoNamespace, adoption: &input.Inventory,
	}
	return assessPolicy(input, target, options)
}

// Ordinary checks select the applied target. Only adoption binds that target
// to an independently selected, current export.
type configTarget struct {
	policy           evidence.PolicyMapping
	connectionName   string
	openBaoNamespace string
	adoption         *evidence.ConfigInventory
}

func assessPolicy(input ConfigInput, target configTarget, options ConfigOptions) ConfigAssessment {
	if reason := configReads(input, target); reason != "" {
		return ConfigAssessment{ConfigUnknown, reason}
	}
	before, policy := input.Policy.Observations[0], input.Confirm.Observations[0]
	connection := input.Connection.Observations[0]
	if before.Reference.Identity != policy.Reference.Identity ||
		!currentGeneration(before.Generation, policy.Generation) {
		return ConfigAssessment{ConfigUnknown, "policy_changed"}
	}
	if before.Paused || policy.Paused || connection.Paused {
		return ConfigAssessment{ConfigBlocked, "paused"}
	}
	deleting := before.Deleting || policy.Deleting || connection.Deleting
	if target.adoption != nil && (deleting || before.DeletionPolicy != "Retain" || policy.DeletionPolicy != "Retain") {
		return ConfigAssessment{ConfigBlocked, "retention_unconfirmed"}
	}
	if deleting {
		return ConfigAssessment{ConfigBlocked, "deleting"}
	}
	if reason := configStatus(connection.ConfigResource, input.Connection.Collection, options); reason != "" {
		return ConfigAssessment{ConfigUnknown, "connection_" + reason}
	}
	if connection.Ready != evidence.ConditionTrue || connection.ReadyReason != "LoggedIn" {
		return ConfigAssessment{ConfigBlocked, "connection_not_ready"}
	}
	if reason := configStatus(policy.ConfigResource, input.Confirm.Collection, options); reason != "" {
		return ConfigAssessment{ConfigUnknown, "policy_" + reason}
	}
	return comparePolicyReads(input, target, options)
}

func comparePolicyReads(input ConfigInput, target configTarget, options ConfigOptions) ConfigAssessment {
	before, policy := input.Policy.Observations[0], input.Confirm.Observations[0]
	connection := input.Connection.Observations[0]
	var expected evidence.DriftPolicy
	if target.adoption != nil {
		expected = options.ExpectedMode
	}
	if reason := policyFailure(policy); reason != "" {
		return ConfigAssessment{ConfigBlocked, reason}
	}
	result := assessComparison(target, policy, connection, expected)
	if result.State != ConfigMatching && result.State != ConfigChanges {
		return result
	}
	// A status change does not increment generation. A resync can advance the
	// timestamp, but both reads must independently support the same decision.
	if before.DeletionPolicy != policy.DeletionPolicy || before.DriftPolicy != policy.DriftPolicy ||
		before.PolicyName != policy.PolicyName || before.ConnectionName != policy.ConnectionName ||
		before.OpenBaoNamespace != policy.OpenBaoNamespace {
		return ConfigAssessment{ConfigUnknown, "policy_changed"}
	}
	if reason := configStatus(before.ConfigResource, input.Policy.Collection, options); reason != "" {
		return ConfigAssessment{ConfigUnknown, "policy_" + reason}
	}
	initial := assessComparison(target, before, connection, policy.Comparison.EffectiveDriftPolicy)
	if initial.State != ConfigMatching && initial.State != ConfigChanges {
		return initial
	}
	if before.LastSyncTime.Value.After(*policy.LastSyncTime.Value) {
		return ConfigAssessment{ConfigUnknown, "policy_changed"}
	}
	if initial != result || before.Comparison.Action != policy.Comparison.Action {
		return ConfigAssessment{ConfigUnknown, "comparison_changed"}
	}
	return result
}

func policyFailure(policy evidence.ConfigPolicy) string {
	if policy.Ready == evidence.ConditionFalse {
		switch policy.ReadyReason {
		case "Conflict":
			return "policy_conflict"
		case "RequestFailed", "ConnectionFailed", "DeletionFailed", "ReferenceNotFound", "DriftAfterWrite":
			return "policy_not_ready"
		}
	}
	return ""
}

func configReads(input ConfigInput, target configTarget) string {
	for _, step := range []struct {
		label string
		read  evidence.Collection
		count int
	}{
		{"policy", input.Policy.Collection, len(input.Policy.Observations)},
		{"connection", input.Connection.Collection, len(input.Connection.Observations)},
		{"confirmation", input.Confirm.Collection, len(input.Confirm.Observations)},
	} {
		if reason := configReadIssue(step.label, step.read, step.count); reason != "" {
			return reason
		}
	}
	first, connection, last := input.Policy.Collection, input.Connection.Collection, input.Confirm.Collection
	if target.adoption != nil && target.adoption.ExportedAt.After(first.Interval.StartedAt) {
		return "inventory_time_inconsistent"
	}
	policyScope := evidence.Scope{
		Origin: first.Scope.Origin, Group: "config.kubebao.org", Version: "v1alpha1",
		Namespace: target.policy.Namespace, Resource: "openbaopolicies", Name: target.policy.Name, Action: evidence.ReadGet,
	}
	connectionScope := policyScope
	connectionScope.Name, connectionScope.Resource = target.connectionName, "openbaoconnections"
	if first.Interval.CompletedAt.After(connection.Interval.StartedAt) ||
		connection.Interval.CompletedAt.After(last.Interval.StartedAt) ||
		!configScope(first, input.Policy.Observations[0].Reference, policyScope, "OpenBaoPolicy") ||
		!configScope(last, input.Confirm.Observations[0].Reference, policyScope, "OpenBaoPolicy") ||
		!configScope(connection, input.Connection.Observations[0].Reference, connectionScope, "OpenBaoConnection") {
		return "scope_mismatch"
	}
	return ""
}

func configReadIssue(label string, read evidence.Collection, count int) string {
	if read.Validate() != nil {
		return label + "_invalid"
	}
	if read.Outcome != evidence.CollectionComplete {
		return label + "_" + string(read.Outcome)
	}
	if read.Items != 1 || count != 1 {
		return label + "_ambiguous"
	}
	return ""
}

func configScope(read evidence.Collection, ref evidence.Reference, want evidence.Scope, kind string) bool {
	id := ref.Identity
	return read.Scope == want && configReference(ref, kind) &&
		id.Origin == want.Origin && id.Namespace == want.Namespace && id.Name == want.Name &&
		read.Interval.Contains(*ref.CollectedAt.Value)
}

func currentGeneration(generation, observed evidence.Integer) bool {
	return generation.Validate() == nil && observed.Validate() == nil &&
		evidence.CompareGeneration(generation.Value, observed.Value) == evidence.GenerationCurrent
}

func configStatus(resource evidence.ConfigResource, read evidence.Collection, options ConfigOptions) string {
	if resource.Acknowledgement() != evidence.GenerationCurrent || resource.ReadyAcknowledgement() != evidence.GenerationCurrent {
		return "generation_unconfirmed"
	}
	freshness := evidence.AssessFreshness(read.Interval, *resource.Reference.CollectedAt.Value,
		resource.LastSyncTime, options.ReferenceTime, options.MaxAge)
	if freshness != evidence.FreshnessFresh {
		return "sync_" + string(freshness)
	}
	return ""
}

func assessComparison(target configTarget, policy evidence.ConfigPolicy,
	connection evidence.ConfigConnection, expected evidence.DriftPolicy,
) ConfigAssessment {
	comparison := policy.Comparison
	if comparison == nil {
		return ConfigAssessment{ConfigUnknown, "comparison_missing"}
	}
	if !evidence.ValidConfigID(connection.ClusterID) || !evidence.ValidConfigID(comparison.ClusterID) {
		return ConfigAssessment{ConfigUnknown, "cluster_id_missing"}
	}
	if target.adoption != nil && connection.ClusterID != target.adoption.SourceClusterID {
		return ConfigAssessment{ConfigUnknown, "source_cluster_mismatch"}
	}
	if policy.ConnectionName != target.connectionName {
		return ConfigAssessment{ConfigUnknown, "connection_name_mismatch"}
	}
	if reason := connectionBinding(policy, connection); reason != "" {
		return ConfigAssessment{ConfigUnknown, reason}
	}
	if target.openBaoNamespace != policy.OpenBaoNamespace || target.policy.Path != evidence.PolicyPath(policy.PolicyName) {
		return ConfigAssessment{ConfigUnknown, "target_mismatch"}
	}
	mode, source := configMode(policy.DriftPolicy, &connection)
	if source == ModeUnknown || (target.adoption != nil && source == ModeDefault) {
		return ConfigAssessment{ConfigUnknown, "mode_unconfirmed"}
	}
	if expected != "" && mode != expected {
		return ConfigAssessment{ConfigBlocked, "mode_mismatch"}
	}
	return reportedComparison(policy, mode)
}

func reportedComparison(policy evidence.ConfigPolicy, mode evidence.DriftPolicy) ConfigAssessment {
	comparison := policy.Comparison
	if comparison == nil {
		return ConfigAssessment{ConfigUnknown, "comparison_missing"}
	}
	if comparison.Path != evidence.PolicyPath(policy.PolicyName) || comparison.OpenBaoNamespace != policy.OpenBaoNamespace {
		return ConfigAssessment{ConfigUnknown, "target_mismatch"}
	}
	if mode != "" && mode != comparison.EffectiveDriftPolicy {
		return ConfigAssessment{ConfigUnknown, "mode_unconfirmed"}
	}
	if comparison.UnverifiedFields == nil || comparison.DifferingFields == nil {
		return ConfigAssessment{ConfigUnknown, "fields_missing"}
	}
	if len(comparison.UnverifiedFields) != 0 {
		return ConfigAssessment{ConfigUnverified, "unverified_inputs"}
	}
	return policyAction(policy, *comparison)
}

func policyAction(policy evidence.ConfigPolicy, comparison evidence.PolicyComparison) ConfigAssessment {
	noFields := len(comparison.DifferingFields) == 0
	if policy.Ready == evidence.ConditionTrue && policy.ReadyReason == "Synced" && comparison.Action == evidence.PolicyNone && noFields {
		return ConfigAssessment{ConfigMatching, "no_write"}
	}
	if policy.Ready == evidence.ConditionFalse && policy.ReadyReason == "DriftDetected" &&
		comparison.EffectiveDriftPolicy == evidence.Observe {
		if comparison.Action == evidence.PolicyCreate && noFields ||
			comparison.Action == evidence.PolicyUpdate && slices.Equal(comparison.DifferingFields, []string{"policy"}) {
			return ConfigAssessment{ConfigChanges, "write_pending"}
		}
	}
	return ConfigAssessment{ConfigUnknown, "comparison_inconsistent"}
}
