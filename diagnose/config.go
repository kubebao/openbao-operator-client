package diagnose

import (
	"cmp"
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
	// ConfigChanges means a verified comparison reports a missing or differing policy.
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
	// Established requires two consistent Enforce decisions and a current match.
	Established bool `json:"established,omitempty"`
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
		return ConfigAssessment{State: ConfigUnknown, Reason: reason}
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
		return ConfigAssessment{State: ConfigUnknown, Reason: reason}
	}
	before, policy := input.Policy.Observations[0], input.Confirm.Observations[0]
	connection := input.Connection.Observations[0]
	if reason := configIdentity(target, before, policy, connection); reason != "" {
		return ConfigAssessment{State: ConfigUnknown, Reason: reason}
	}
	if reason := configBlocker(target, before, policy, connection); reason != "" {
		return ConfigAssessment{State: ConfigBlocked, Reason: reason}
	}
	for _, sample := range []evidence.ConfigPolicy{policy, before} {
		if reason := policyTimingIssue(sample); reason != "" {
			return ConfigAssessment{State: ConfigUnknown, Reason: reason}
		}
	}
	if changedReview(before.Enforcement, policy.Enforcement) {
		return ConfigAssessment{State: ConfigUnknown, Reason: "enforcement_changed"}
	}
	if reason := configStatus(connection.ConfigResource, input.Connection.Collection, options); reason != "" {
		return ConfigAssessment{State: ConfigUnknown, Reason: "connection_" + reason}
	}
	if connection.Ready != evidence.ConditionTrue || connection.ReadyReason != "LoggedIn" {
		return ConfigAssessment{State: ConfigUnknown, Reason: "connection_not_ready"}
	}
	for _, sample := range []evidence.ConfigPolicy{policy, before} {
		if activating(sample.Enforcement) {
			return ConfigAssessment{State: ConfigUnknown, Reason: enforcementIssue(sample, &connection, options)}
		}
	}
	if reason := configStatus(policy.ConfigResource, input.Confirm.Collection, options); reason != "" {
		return ConfigAssessment{State: ConfigUnknown, Reason: "policy_" + reason}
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
	result := assessComparison(policy, connection, expected)
	if result.State != ConfigMatching && result.State != ConfigChanges {
		return result
	}
	// A status change does not increment generation. A resync can advance the
	// timestamp, but both reads must independently support the same decision.
	if reason := configStatus(before.ConfigResource, input.Policy.Collection, options); reason != "" {
		return ConfigAssessment{State: ConfigUnknown, Reason: "policy_" + reason}
	}
	initial := assessComparison(before, connection, policy.Comparison.EffectiveDriftPolicy)
	if initial.State != ConfigMatching && initial.State != ConfigChanges {
		return initial
	}
	if before.LastSyncTime.Value.After(*policy.LastSyncTime.Value) {
		return ConfigAssessment{State: ConfigUnknown, Reason: "policy_changed"}
	}
	if initial != result || before.Comparison.Action != policy.Comparison.Action ||
		!sameWrite(before.LastWrite, policy.LastWrite) {
		return ConfigAssessment{State: ConfigUnknown, Reason: "comparison_changed"}
	}
	for _, sample := range []evidence.ConfigPolicy{policy, before} {
		if reason := enforcementIssue(sample, &connection, options); reason != "" {
			return ConfigAssessment{State: ConfigUnknown, Reason: reason}
		}
	}
	if !sameDecision(before.Enforcement, policy.Enforcement) {
		return ConfigAssessment{State: ConfigUnknown, Reason: "enforcement_changed"}
	}
	result.Established = result.State == ConfigMatching && policy.DriftPolicy == evidence.Enforce
	return result
}

func sameWrite(first, last *evidence.PolicyWrite) bool {
	return first == last || first != nil && last != nil && *first == *last
}

// A conflicting identity invalidates the selection even when another fact is missing.
func configIdentity(target configTarget, before, policy evidence.ConfigPolicy, connection evidence.ConfigConnection) string {
	if before.Reference.Identity != policy.Reference.Identity || !currentGeneration(before.Generation, policy.Generation) {
		return "policy_changed"
	}
	if target.adoption != nil && connection.ClusterID != "" && connection.ClusterID != target.adoption.SourceClusterID {
		return "source_cluster_mismatch"
	}
	for _, sample := range []evidence.ConfigPolicy{policy, before} {
		if reason := PolicyBinding(sample, target.connectionName); reason != "" {
			return reason
		}
		if reason := connectionBinding(sample, connection); reason != "" {
			return reason
		}
		if target.openBaoNamespace != sample.OpenBaoNamespace || target.policy.Path != evidence.PolicyPath(sample.PolicyName) {
			return "target_mismatch"
		}
		if c := sample.Comparison; c != nil && (c.Path != target.policy.Path || c.OpenBaoNamespace != target.openBaoNamespace) {
			return "target_mismatch"
		}
	}
	if before.DeletionPolicy != policy.DeletionPolicy && target.adoption == nil ||
		before.DriftPolicy != policy.DriftPolicy || before.PolicyName != policy.PolicyName ||
		before.InitialSyncPolicy != policy.InitialSyncPolicy {
		return "policy_changed"
	}
	return ""
}

func configBlocker(target configTarget, before, policy evidence.ConfigPolicy, connection evidence.ConfigConnection) string {
	if currentHold(before) || currentHold(policy) {
		return "enforcement_held"
	}
	if before.Paused || policy.Paused || connection.Paused {
		return "paused"
	}
	deleting := before.Deleting || policy.Deleting || connection.Deleting
	if target.adoption != nil && deleting || before.DeletionPolicy != "Retain" || policy.DeletionPolicy != "Retain" {
		return "retention_unconfirmed"
	}
	if deleting {
		return "deleting"
	}
	first, last := policyFailure(before), policyFailure(policy)
	if first == "policy_conflict" || last == "policy_conflict" {
		return "policy_conflict"
	}
	if connectionFailure(connection) {
		return "connection_not_ready"
	}
	return cmp.Or(last, first)
}

func currentConfig(r evidence.ConfigResource) bool {
	return r.Acknowledgement() == evidence.GenerationCurrent && r.ReadyAcknowledgement() == evidence.GenerationCurrent
}

func stalled(r evidence.ConfigResource) bool {
	return r.Stalled == evidence.ConditionTrue && currentGeneration(r.Generation, r.StalledGeneration)
}

func connectionFailure(c evidence.ConfigConnection) bool {
	return stalled(c.ConfigResource) || currentConfig(c.ConfigResource) && (c.Problem != nil || c.Ready == evidence.ConditionFalse)
}

func policyFailure(policy evidence.ConfigPolicy) string {
	current := currentConfig(policy.ConfigResource)
	if current && policy.Ready == evidence.ConditionFalse && policy.ReadyReason == "Conflict" {
		return "policy_conflict"
	}
	if stalled(policy.ConfigResource) {
		return "policy_not_ready"
	}
	if current && retryingComparison(policy) {
		return ""
	}
	if current && policy.Problem != nil {
		return "policy_not_ready"
	}
	if current && policy.Ready == evidence.ConditionFalse {
		switch policy.ReadyReason {
		case "DriftAfterWrite":
			if policy.Comparison == nil {
				return "policy_not_ready"
			}
		case "RequestFailed", "ConnectionFailed", "DeletionFailed", "ReferenceNotFound", "InitialComparisonFailed",
			"VerificationFailed", "Paused", "LoginFailed", "":
			return "policy_not_ready"
		}
	}
	return ""
}

// A preliminary read failure permits another observation only with a
// persisted Pending decision. It does not imply a timeout or a denied request.
func retryingComparison(policy evidence.ConfigPolicy) bool {
	return policy.Enforcement != nil && policy.Enforcement.State == evidence.EnforcementPending &&
		policy.Ready == evidence.ConditionFalse && policy.ReadyReason == "InitialComparisonFailed" &&
		policy.Problem != nil && policy.Problem.Source == "OpenBao" && policy.Problem.Stage == "Compare" &&
		(policy.Problem.Code == "Timeout" || policy.Problem.Code == "RequestFailed")
}

// Completion can predate an acknowledged write while verification is pending.
// Such a timestamp cannot support a comparison made after the write.
func policyTimingIssue(policy evidence.ConfigPolicy) string {
	start, sync := policy.ReadStartedAt, policy.LastSyncTime.Value
	if start.State == evidence.ValueInvalid || (start != evidence.Timestamp{} && start.Validate() != nil) ||
		start.Value != nil && (policy.Comparison == nil || sync == nil || start.Value.After(*sync)) {
		return "policy_sync_inconsistent"
	}
	if write := policy.LastWrite; write != nil {
		if !write.Valid() || policy.Generation.Value != nil && write.Generation > *policy.Generation.Value ||
			write.AcknowledgedAt.After(*policy.Reference.CollectedAt.Value) {
			return "policy_sync_inconsistent"
		}
		if policy.Comparison != nil && (start.Value != nil && start.Value.Before(write.AcknowledgedAt) ||
			sync != nil && sync.Before(write.AcknowledgedAt)) {
			return "policy_sync_inconsistent"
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
	if !currentConfig(resource) || resource.Stalled == evidence.ConditionTrue && !stalled(resource) {
		return "generation_unconfirmed"
	}
	freshness := evidence.AssessFreshness(read.Interval, *resource.Reference.CollectedAt.Value,
		resource.LastSyncTime, options.ReferenceTime, options.MaxAge)
	if freshness != evidence.FreshnessFresh {
		return "sync_" + string(freshness)
	}
	return ""
}

func assessComparison(policy evidence.ConfigPolicy,
	connection evidence.ConfigConnection, expected evidence.DriftPolicy,
) ConfigAssessment {
	comparison := policy.Comparison
	if comparison == nil {
		return ConfigAssessment{State: ConfigUnknown, Reason: "comparison_missing"}
	}
	if !evidence.ValidConfigID(connection.ClusterID) || !evidence.ValidConfigID(comparison.ClusterID) {
		return ConfigAssessment{State: ConfigUnknown, Reason: "cluster_id_missing"}
	}
	mode, source := configMode(policy.DriftPolicy, nil)
	if source == ModeUnknown {
		return ConfigAssessment{State: ConfigUnknown, Reason: "mode_unconfirmed"}
	}
	if expected != "" && mode != expected {
		return ConfigAssessment{State: ConfigBlocked, Reason: "mode_mismatch"}
	}
	return reportedComparison(policy, mode)
}

func reportedComparison(policy evidence.ConfigPolicy, mode evidence.DriftPolicy) ConfigAssessment {
	comparison := policy.Comparison
	if comparison == nil {
		return ConfigAssessment{State: ConfigUnknown, Reason: "comparison_missing"}
	}
	if comparison.Path != evidence.PolicyPath(policy.PolicyName) || comparison.OpenBaoNamespace != policy.OpenBaoNamespace {
		return ConfigAssessment{State: ConfigUnknown, Reason: "target_mismatch"}
	}
	if mode != "" && mode != comparison.EffectiveDriftPolicy {
		return ConfigAssessment{State: ConfigUnknown, Reason: "mode_unconfirmed"}
	}
	if comparison.UnverifiedFields == nil || comparison.DifferingFields == nil {
		return ConfigAssessment{State: ConfigUnknown, Reason: "fields_missing"}
	}
	if len(comparison.UnverifiedFields) != 0 {
		return ConfigAssessment{State: ConfigUnverified, Reason: "unverified_inputs"}
	}
	return policyAction(policy, *comparison)
}

func policyAction(policy evidence.ConfigPolicy, comparison evidence.PolicyComparison) ConfigAssessment {
	noFields := len(comparison.DifferingFields) == 0
	if policy.Ready == evidence.ConditionTrue && policy.ReadyReason == "Synced" && comparison.Action == evidence.PolicyNone && noFields {
		return ConfigAssessment{State: ConfigMatching, Reason: "no_write"}
	}
	if policy.Ready == evidence.ConditionFalse && policyDifference(comparison) {
		switch {
		case policy.ReadyReason == "DriftDetected" && comparison.EffectiveDriftPolicy == evidence.Observe:
			return ConfigAssessment{State: ConfigChanges, Reason: "observe_drift"}
		case policy.ReadyReason == "DriftAfterWrite" && comparison.EffectiveDriftPolicy == evidence.Enforce:
			return ConfigAssessment{State: ConfigChanges, Reason: "drift_after_write"}
		}
	}
	return ConfigAssessment{State: ConfigUnknown, Reason: "comparison_inconsistent"}
}

func policyDifference(comparison evidence.PolicyComparison) bool {
	return comparison.Action == evidence.PolicyCreate && len(comparison.DifferingFields) == 0 ||
		comparison.Action == evidence.PolicyUpdate && slices.Equal(comparison.DifferingFields, []string{"policy"})
}
