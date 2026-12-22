package diagnose

import (
	"slices"
	"strings"

	"github.com/kubebao/openbao-operator-client/evidence"
)

// ConfigDependents groups policies by the strength of the reported connection binding.
// Complete describes coverage of the namespaced LIST, independent of individual bindings.
type ConfigDependents struct {
	Rejections []evidence.ConfigRejection `json:"rejections,omitempty"`
	Confirmed  []evidence.ConfigPolicy    `json:"confirmed"`
	Unverified []evidence.ConfigPolicy    `json:"unverified"`
	Complete   bool                       `json:"complete"`
	Reason     string                     `json:"reason,omitempty"`
}

// PolicyDependents restricts diagnosis to policies in the selected connection's namespace.
// A name can select a candidate. Only a current UID binding confirms the relationship.
// Incomplete lists retain admitted observations and cannot establish absence.
func PolicyDependents(connection evidence.ConfigConnection, policies ResourceInput[evidence.ConfigPolicy]) ConfigDependents {
	result := ConfigDependents{Confirmed: []evidence.ConfigPolicy{}, Unverified: []evidence.ConfigPolicy{}}
	read := policies.Collection
	if reason := dependentListIssue(connection, policies); reason != "" {
		result.Reason = reason
		return result
	}
	for _, policy := range policies.Observations {
		if policy.ConnectionName != connection.Reference.Identity.Name {
			continue
		}
		if confirmedDependent(policy, connection) {
			result.Confirmed = append(result.Confirmed, policy)
		} else {
			result.Unverified = append(result.Unverified, policy)
		}
	}
	byName := func(a, b evidence.ConfigPolicy) int {
		return strings.Compare(a.Reference.Identity.Name, b.Reference.Identity.Name)
	}
	slices.SortFunc(result.Confirmed, byName)
	slices.SortFunc(result.Unverified, byName)
	result.Rejections = slices.Clone(read.Rejections)
	result.Complete = read.Outcome == evidence.CollectionComplete
	if !result.Complete {
		result.Reason = "policies_" + string(read.Outcome)
	}
	return result
}

// A comparison can identify a dependent without proving establishment.
// Historical pins on a hold describe the earlier target. A conflicting
// current decision leaves the association unverified.
func confirmedDependent(p evidence.ConfigPolicy, c evidence.ConfigConnection) bool {
	if p.Comparison == nil || p.Acknowledgement() != evidence.GenerationCurrent || connectionBinding(p, c) != "" ||
		p.EnforcementIssue != "" {
		return false
	}
	d := p.Enforcement
	return d == nil || d.PolicyUID == p.Reference.Identity.UID && (reportedHold(p) || decisionBound(p, &c))
}

func dependentListIssue(connection evidence.ConfigConnection, policies ResourceInput[evidence.ConfigPolicy]) string {
	if !configReference(connection.Reference, "OpenBaoConnection") {
		return "connection_invalid"
	}
	id, read := connection.Reference.Identity, policies.Collection
	scope := evidence.Scope{
		Origin: id.Origin, Group: id.Group, Version: "v1alpha1",
		Resource: "openbaopolicies", Namespace: id.Namespace, Action: evidence.ReadList,
	}
	if read.Validate() != nil || read.Items != len(policies.Observations)+len(read.Rejections) {
		return "policies_invalid"
	}
	if read.Scope != scope {
		return "scope_mismatch"
	}
	names, uids := map[string]bool{}, map[string]bool{id.UID: true}
	for _, rejection := range read.Rejections {
		p := rejection.Reference.Identity
		if names[p.Name] || uids[p.UID] {
			return "policies_ambiguous"
		}
		names[p.Name], uids[p.UID] = true, true
	}
	for _, policy := range policies.Observations {
		ref := policy.Reference
		p := ref.Identity
		if PolicyBinding(policy, policy.ConnectionName) != "" || p.Origin != id.Origin || p.Namespace != id.Namespace ||
			!read.Interval.Contains(*ref.CollectedAt.Value) {
			return "scope_mismatch"
		}
		if names[p.Name] || uids[p.UID] {
			return "policies_ambiguous"
		}
		names[p.Name], uids[p.UID] = true, true
	}
	return ""
}

// Check every supplied binding. Inspection can show a declared default without
// a comparison. Callers that confirm an association must require the comparison.
func connectionBinding(policy evidence.ConfigPolicy, connection evidence.ConfigConnection) string {
	id, selected := policy.Reference.Identity, connection.Reference.Identity
	if !configReference(connection.Reference, "OpenBaoConnection") || id.Origin != selected.Origin || id.Namespace != selected.Namespace {
		return "scope_mismatch"
	}
	if policy.ConnectionName != selected.Name {
		return "connection_name_mismatch"
	}
	c := policy.Comparison
	if id.UID == selected.UID || (c != nil && c.ConnectionUID != selected.UID) {
		return "connection_uid_mismatch"
	}
	if c != nil {
		if !currentGeneration(connection.Generation, c.ConnectionGeneration) {
			return "connection_generation_unconfirmed"
		}
		if connection.ClusterID != "" && c.ClusterID != connection.ClusterID {
			return "source_cluster_mismatch"
		}
	}
	return ""
}
