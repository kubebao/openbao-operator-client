package adapter

import (
	"cmp"
	"regexp"
	"time"

	"github.com/kubebao/openbao-operator-client/evidence"
)

var policyDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// A decision can fail projection independently of the comparison and the
// operator's current problem. Never retain the digest or unrecognized values.
func projectEnforcement(object, spec map[string]any, policy *evidence.ConfigPolicy) {
	choice, issue := initialChoice(spec)
	policy.InitialSyncPolicy, policy.EnforcementIssue = choice, issue
	raw, state := objectAt(object, "status", "enforcement")
	switch state {
	case evidence.ObjectAbsent, evidence.ObjectUnknown:
		return
	case evidence.ObjectReported:
		decision, problem := enforcementDecision(raw)
		policy.Enforcement = decision
		policy.EnforcementIssue = cmp.Or(problem, issue)
	default:
		policy.EnforcementIssue = evidence.EnforcementInvalid
	}
}

func initialChoice(raw map[string]any) (evidence.InitialSyncPolicy, evidence.EnforcementIssue) {
	value := text(raw, true, "initialSyncPolicy")
	switch value.State {
	case evidence.ValueUnknown:
		return "", ""
	case evidence.ValueReported:
		if choice := evidence.InitialSyncPolicy(*value.Value); choice.Valid() {
			return choice, ""
		}
		return "", evidence.EnforcementUnsupported
	default:
		return "", evidence.EnforcementInvalid
	}
}

func enforcementDecision(raw map[string]any) (*evidence.PolicyEnforcement, evidence.EnforcementIssue) {
	state := evidence.EnforcementState(required(raw, "state"))
	reason := evidence.EnforcementReason(required(raw, "reason"))
	if state == "" || reason == "" {
		return nil, evidence.EnforcementInvalid
	}
	if !state.ValidReason(reason) {
		return nil, evidence.EnforcementUnsupported
	}
	decision := &evidence.PolicyEnforcement{State: state, Reason: reason}
	var hold *evidence.PolicyEnforcement
	if state == evidence.EnforcementHeld {
		// Even an incomplete set of historical pins cannot release a reported hold.
		unknown := evidence.Timestamp{State: evidence.ValueUnknown}
		hold = &evidence.PolicyEnforcement{
			State:           state,
			Reason:          reason,
			EstablishedAt:   unknown,
			ReviewStartedAt: unknown,
			ModifiedAt:      unknown,
		}
	}
	if !onlyConfigFields(raw, "state", "reason", "policyUID", "throughGeneration", "inputDigest", "initialSyncPolicy",
		"connectionKind", "connectionNamespace", "connectionName", "connectionUID", "connectionGeneration",
		"clusterID", "openBaoNamespace", "path", "activationGeneration", "establishedAt", "reviewStartedAt", "reviewAction",
		"version", "modifiedAt") {
		return hold, evidence.EnforcementUnsupported
	}
	choice, issue := initialChoice(raw)
	if issue != "" {
		return hold, issue
	}
	decision.InitialSyncPolicy = choice
	if !policyDigest.MatchString(required(raw, "inputDigest")) ||
		!decisionBinding(raw, decision) || !decisionProgress(raw, decision) {
		return hold, evidence.EnforcementInvalid
	}
	return decision, ""
}

func decisionBinding(raw map[string]any, d *evidence.PolicyEnforcement) bool {
	d.PolicyUID = required(raw, "policyUID")
	d.ConnectionKind = required(raw, "connectionKind")
	d.ConnectionName = required(raw, "connectionName")
	d.ConnectionUID = required(raw, "connectionUID")
	d.ClusterID = required(raw, "clusterID")
	d.Path = required(raw, "path")
	// The root namespace and a cluster connection scope are explicit empty strings.
	var scope, namespace bool
	d.ConnectionNamespace, scope = raw["connectionNamespace"].(string)
	d.OpenBaoNamespace, namespace = raw["openBaoNamespace"].(string)
	generation := integer(raw, "connectionGeneration")
	if !scope || !namespace || generation.Value == nil {
		return false
	}
	d.ConnectionGeneration = *generation.Value
	return d.ValidBinding()
}

func decisionProgress(raw map[string]any, d *evidence.PolicyEnforcement) bool {
	through := integer(raw, "throughGeneration")
	if through.Value == nil || *through.Value <= 0 {
		return false
	}
	d.ThroughGeneration = *through.Value
	for key, dst := range map[string]*int64{"activationGeneration": &d.ActivationGeneration, "version": &d.Version} {
		value := integer(raw, key)
		if value.State == evidence.ValueUnknown {
			continue
		}
		if value.Value == nil || *value.Value <= 0 {
			return false
		}
		*dst = *value.Value
	}
	d.EstablishedAt = decisionTime(raw, "establishedAt")
	d.ReviewStartedAt = decisionTime(raw, "reviewStartedAt")
	d.ModifiedAt = configTimestamp(raw, "modifiedAt")
	action := enumText(raw, []string{"Create", "Update", "None"}, "reviewAction")
	if action.Value != nil {
		d.ReviewAction = evidence.PolicyAction(*action.Value)
	}
	return action.State != evidence.ValueInvalid && d.ValidProgress()
}

func decisionTime(raw map[string]any, key string) evidence.Timestamp {
	at := configTimestamp(raw, key)
	if at.Value != nil && at.Value.Format(time.RFC3339) != required(raw, key) {
		return evidence.Timestamp{State: evidence.ValueInvalid}
	}
	return at
}
