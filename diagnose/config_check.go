package diagnose

import (
	"slices"

	"github.com/kubebao/openbao-operator-client/evidence"
)

// CheckPolicy checks the applied policy against a caller-selected namespaced connection.
// The caller must check PolicyBinding before fetching that connection and pin the policy UID
// on the final GET. Inventory and ExpectedMode apply only to AssessConfig.
func CheckPolicy(input ConfigInput, connectionName string, options ConfigOptions) RequirementResult {
	result := requirementResult(RequireMatch)
	read := input.Policy.Collection
	if reason := configReadIssue("policy", read, len(input.Policy.Observations)); reason != "" {
		return result.incomplete(reason, false)
	}
	policy := input.Policy.Observations[0]
	scope := evidence.Scope{
		Origin: read.Scope.Origin, Group: "config.kubebao.org", Version: "v1alpha1",
		Resource: "openbaopolicies", Namespace: read.Scope.Namespace, Name: read.Scope.Name, Action: evidence.ReadGet,
	}
	if !configScope(read, policy.Reference, scope, "OpenBaoPolicy") {
		return result.incomplete("scope_mismatch", false)
	}
	if reason := PolicyBinding(policy, connectionName); reason != "" {
		result.Findings = InspectPolicy(policy, nil, options).Findings
		return result.incomplete(reason, false)
	}
	target := configTarget{
		policy:         evidence.PolicyMapping{Namespace: scope.Namespace, Name: scope.Name, Path: evidence.PolicyPath(policy.PolicyName)},
		connectionName: connectionName, openBaoNamespace: policy.OpenBaoNamespace,
	}
	assessment := assessPolicy(input, target, options)
	result = policyFindings(result, input, scope, options)
	switch assessment.State {
	case ConfigMatching, ConfigChanges:
		return result.decided(assessment.State == ConfigMatching, assessment.Reason)
	default:
		return result.incomplete(assessment.Reason, retryPolicy(input, assessment.Reason))
	}
}

// Prefer the most recent report of each issue. A failed or incomplete
// confirmation cannot erase evidence observed on the first GET.
func policyFindings(result RequirementResult, input ConfigInput, scope evidence.Scope, options ConfigOptions) RequirementResult {
	policy := input.Policy.Observations[0]
	var selected *evidence.ConfigConnection
	connection := input.Connection
	connectionScope := scope
	connectionScope.Name, connectionScope.Resource = policy.ConnectionName, "openbaoconnections"
	if configReadIssue("connection", connection.Collection, len(connection.Observations)) == "" &&
		configScope(connection.Collection, connection.Observations[0].Reference, connectionScope, "OpenBaoConnection") {
		selected = &connection.Observations[0]
		result.Findings = append(result.Findings, InspectConnection(*selected, options).Findings...)
	}
	last := input.Confirm
	if configReadIssue("confirmation", last.Collection, len(last.Observations)) == "" {
		candidate := last.Observations[0]
		if configScope(last.Collection, candidate.Reference, scope, "OpenBaoPolicy") &&
			candidate.Reference.Identity == policy.Reference.Identity && currentGeneration(policy.Generation, candidate.Generation) {
			result.Findings = append(result.Findings, InspectPolicy(candidate, selected, options).Findings...)
		}
	}
	for _, earlier := range InspectPolicy(policy, selected, options).Findings {
		if !slices.ContainsFunc(result.Findings, func(f Finding) bool {
			return f.Subject == earlier.Subject && f.Rule == earlier.Rule
		}) {
			result.Findings = append(result.Findings, earlier)
		}
	}
	return result
}

// Only lagging observations can improve without choosing a different target.
// The consumer also checks its original UID and generation pins across polls.
func retryPolicy(input ConfigInput, reason string) bool {
	switch reason {
	case "comparison_missing",
		"comparison_changed",
		"policy_sync_unknown",
		"policy_sync_stale",
		"connection_sync_unknown",
		"connection_sync_stale",
		"policy_generation_unconfirmed",
		"connection_generation_unconfirmed":
	default:
		return false
	}
	initial, final := input.Policy.Observations[0], input.Confirm.Observations[0]
	connection := input.Connection.Observations[0]
	if connection.Ready == evidence.ConditionFalse {
		return false
	}
	for _, r := range []evidence.ConfigResource{initial.ConfigResource, final.ConfigResource, connection.ConfigResource} {
		if !canWaitForGeneration(r.Generation, r.ObservedGeneration) || !canWaitForGeneration(r.Generation, r.ReadyGeneration) {
			return false
		}
	}
	for _, policy := range []evidence.ConfigPolicy{initial, final} {
		if policy.ConnectionName != connection.Reference.Identity.Name || policyFailure(policy) != "" {
			return false
		}
		if policy.Comparison != nil && (connectionBinding(policy, connection) != "" || len(policy.Comparison.UnverifiedFields) > 0) {
			return false
		}
	}
	return true
}
