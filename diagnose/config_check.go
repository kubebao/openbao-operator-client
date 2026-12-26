package diagnose

import (
	"slices"

	"github.com/kubebao/openbao-operator-client/evidence"
)

// CheckPolicy checks the applied policy against a caller-selected namespaced connection.
// The caller must check PolicyBinding before fetching that connection and pin the policy UID
// on the final GET. Inventory and ExpectedMode apply only to AssessConfig.
func CheckPolicy(input ConfigInput, connectionName string, options ConfigOptions) RequirementResult {
	return checkPolicy(input, connectionName, options, RequireMatch)
}

// CheckPolicyEstablished additionally requires current enforcement. A verified
// Observe match never establishes authority to correct the target.
func CheckPolicyEstablished(input ConfigInput, connectionName string, options ConfigOptions) RequirementResult {
	return checkPolicy(input, connectionName, options, RequireEstablished)
}

func checkPolicy(input ConfigInput, connectionName string, options ConfigOptions, requirement Requirement) RequirementResult {
	result := requirementResult(requirement)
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
		return withInspection(result.incomplete(reason, false), InspectPolicy(policy, nil, options))
	}
	target := configTarget{
		policy:         evidence.PolicyMapping{Namespace: scope.Namespace, Name: scope.Name, Path: evidence.PolicyPath(policy.PolicyName)},
		connectionName: connectionName, openBaoNamespace: policy.OpenBaoNamespace,
	}
	assessment := assessPolicy(input, target, options)
	switch assessment.State {
	case ConfigMatching, ConfigChanges:
		if requirement == RequireEstablished && policy.DriftPolicy != evidence.Enforce {
			result = result.incomplete("enforcement_not_requested", false)
		} else {
			result = result.decided(assessment.State == ConfigMatching, assessment.Reason)
			result.Established = assessment.Established
		}
	case ConfigBlocked:
		if assessment.Reason == "enforcement_held" {
			result.State, result.Reason = Blocked, assessment.Reason
		} else {
			result = result.incomplete(assessment.Reason, false)
		}
	default:
		result = result.incomplete(assessment.Reason, false)
	}
	result = policyFindings(result, input, scope, options)
	if result.State == Incomplete {
		result.Retryable = (requirement != RequireEstablished || policy.DriftPolicy == evidence.Enforce) &&
			retryPolicy(input, result.Missing)
	}
	return result
}

func withInspection(result RequirementResult, inspection ConfigInspection) RequirementResult {
	for _, issue := range inspection.Missing {
		if !slices.Contains(result.Missing, issue) {
			result.Missing = append(result.Missing, issue)
		}
	}
	for _, finding := range inspection.Findings {
		if !slices.ContainsFunc(result.Findings, func(f Finding) bool {
			return f.Subject == finding.Subject && f.Rule == finding.Rule && f.Subsubject == finding.Subsubject
		}) {
			result.Findings = append(result.Findings, finding)
		}
	}
	return result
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
		result = withInspection(result, InspectConnection(*selected, options))
	}
	first := InspectPolicy(policy, selected, options)
	last := input.Confirm
	if configReadIssue("confirmation", last.Collection, len(last.Observations)) == "" {
		candidate := last.Observations[0]
		if configScope(last.Collection, candidate.Reference, scope, "OpenBaoPolicy") &&
			candidate.Reference.Identity == policy.Reference.Identity && currentGeneration(policy.Generation, candidate.Generation) {
			confirmation := InspectPolicy(candidate, selected, options)
			result = withInspection(result, confirmation)
			distinguishFirstFailures(policy, candidate, first, confirmation)
		}
	}
	return withInspection(result, first)
}

// Distinguish failures that share a rule and subject. A repeated report
// keeps only the confirmation's references and usual finding key.
func distinguishFirstFailures(before, after evidence.ConfigPolicy, first, last ConfigInspection) {
	for i := range first.Findings {
		f := &first.Findings[i]
		if !slices.ContainsFunc(last.Findings, func(other Finding) bool { return other.Rule == f.Rule }) {
			continue
		}
		switch f.Rule {
		case RuleConfigPolicy:
			if samePolicyFailure(before, after, first.Problem, last.Problem) {
				continue
			}
		case RuleConfigHold:
			if before.Enforcement.Reason == after.Enforcement.Reason {
				continue
			}
		default:
			continue
		}
		f.Subsubject = "first-read"
		if f.Rule == RuleConfigPolicy && first.Problem != nil {
			f.Summary = "The first policy read reported " + configProblemText(first.Problem) + "."
		} else {
			f.Summary += " This finding comes from the first policy read."
		}
	}
}

// Match the precedence in configFailureFinding. A typed confirmation can
// refine the same Ready failure, but a generic report cannot replace a
// previously observed problem.
func samePolicyFailure(before, after evidence.ConfigPolicy, first, last *evidence.ConfigProblem) bool {
	if first != nil {
		return last != nil && *first == *last
	}
	if stalled(before.ConfigResource) {
		return last == nil && stalled(after.ConfigResource)
	}
	if last == nil && stalled(after.ConfigResource) {
		return false
	}
	return before.ReadyReason == after.ReadyReason
}

// Only lagging observations can improve without choosing a different target.
// The consumer also checks its original UID and generation pins across polls.
func retryPolicy(input ConfigInput, missing []string) bool {
	// A lagging observation cannot make an independent contradiction retryable.
	for _, reason := range missing {
		switch reason {
		case "enforcement_pending", "enforcement_checking", "comparison_missing", "comparison_changed",
			"policy_sync_unknown", "policy_sync_stale", "connection_sync_unknown", "connection_sync_stale",
			"policy_generation_unconfirmed", "connection_generation_unconfirmed",
			"policy_ready_unknown", "connection_ready_unknown":
		default:
			return false
		}
	}
	if len(input.Policy.Observations) != 1 || len(input.Connection.Observations) != 1 || len(input.Confirm.Observations) != 1 {
		return false
	}
	initial, final := input.Policy.Observations[0], input.Confirm.Observations[0]
	connection := input.Connection.Observations[0]
	// A stale sync or missing comparison can precede the decision check.
	// Neither gap permits a retry across two different establishments.
	if a, b := initial.Enforcement, final.Enforcement; a != nil && b != nil &&
		a.State == evidence.EnforcementEstablished && b.State == evidence.EnforcementEstablished && !sameDecision(a, b) {
		return false
	}
	// A mismatched comparison generation breaks the pin. A lagging status
	// generation on the selected connection can still catch up.
	if reportedHold(initial) || reportedHold(final) || connectionBinding(initial, connection) != "" ||
		connectionBinding(final, connection) != "" {
		return false
	}
	for _, r := range []evidence.ConfigResource{initial.ConfigResource, final.ConfigResource, connection.ConfigResource} {
		if !canWaitForGeneration(r.Generation, r.ObservedGeneration) || !canWaitForGeneration(r.Generation, r.ReadyGeneration) ||
			r.Stalled == evidence.ConditionTrue && !canWaitForGeneration(r.Generation, r.StalledGeneration) {
			return false
		}
	}
	return true
}
