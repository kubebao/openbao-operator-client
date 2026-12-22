package adapter

import (
	"slices"
	"strings"

	"github.com/kubebao/openbao-operator-client/evidence"
)

// ProjectConfigPolicyList projects one OpenBaoPolicyList page without retaining policy documents.
func ProjectConfigPolicyList(raw []byte, options ProjectionOptions) (Page[evidence.ConfigPolicy], error) {
	return projectListPage(raw, options, "OpenBaoPolicy", configPolicyListRow)
}

// ProjectConfigConnectionList projects one namespaced OpenBaoConnectionList page without login settings.
func ProjectConfigConnectionList(raw []byte, options ProjectionOptions) (Page[evidence.ConfigConnection], error) {
	return projectListPage(raw, options, "OpenBaoConnection", configConnectionRow)
}

// ProjectConfigPolicy selects an OpenBaoPolicy target and the operator's structured comparison.
// Neither the HCL document nor condition messages enter the projection.
func ProjectConfigPolicy(raw []byte, options ProjectionOptions) (evidence.ConfigPolicy, error) {
	policy, rejected, err := configPolicyRow(raw, options)
	if rejected != nil {
		return evidence.ConfigPolicy{}, &ProjectionError{Code: CodeUnsupportedContract}
	}
	return policy, err
}

func configPolicyListRow(raw []byte, options ProjectionOptions) (evidence.ConfigPolicy, *evidence.ConfigRejection, error) {
	policy, rejected, err := configPolicyRow(raw, options)
	if policy.EnforcementIssue != "" {
		reason := evidence.InvalidEnforcement
		if policy.EnforcementIssue == evidence.EnforcementUnsupported {
			reason = evidence.UnsupportedEnforcement
		}
		return evidence.ConfigPolicy{}, &evidence.ConfigRejection{Reference: policy.Reference, Reason: reason}, nil
	}
	return policy, rejected, err
}

func configPolicyRow(raw []byte, options ProjectionOptions) (evidence.ConfigPolicy, *evidence.ConfigRejection, error) {
	object, resource, err := configResource(raw, options, "OpenBaoPolicy")
	if err != nil {
		return evidence.ConfigPolicy{}, nil, err
	}
	spec, _ := objectAt(object, "spec")
	policy := evidence.ConfigPolicy{
		ConfigResource: resource,
		PolicyName:     resource.Reference.Identity.Name,
		DeletionPolicy: required(spec, "deletionPolicy"),
	}
	if _, found := spec["name"]; found {
		policy.PolicyName = required(spec, "name")
	}
	if evidence.PolicyPath(policy.PolicyName) == "" || strings.EqualFold(policy.PolicyName, "root") ||
		(policy.DeletionPolicy != "Retain" && policy.DeletionPolicy != "Delete") {
		return evidence.ConfigPolicy{}, nil, &ProjectionError{Code: CodeInvalidInput}
	}
	reason, err := configDeclaration(spec, &policy)
	if err != nil {
		return evidence.ConfigPolicy{}, nil, err
	}
	// Validate the full projected row even when its declaration is unsupported.
	comparison, state := objectAt(object, "status", "comparison")
	switch state {
	case evidence.ObjectAbsent, evidence.ObjectUnknown:
	case evidence.ObjectReported:
		policy.Comparison = configComparison(comparison, options.Limits.MaxEntries)
		if policy.Comparison == nil {
			return evidence.ConfigPolicy{}, nil, &ProjectionError{Code: CodeInvalidInput}
		}
	default:
		return evidence.ConfigPolicy{}, nil, &ProjectionError{Code: CodeInvalidInput}
	}
	if err := projectPolicyStatus(object, &policy); err != nil {
		return evidence.ConfigPolicy{}, nil, err
	}
	projectEnforcement(object, spec, &policy)
	if reason != "" {
		return evidence.ConfigPolicy{}, &evidence.ConfigRejection{Reference: resource.Reference, Reason: reason}, nil
	}
	return policy, nil, nil
}

func configDeclaration(spec map[string]any, policy *evidence.ConfigPolicy) (evidence.ConfigRejectionReason, error) {
	mode, reason, err := declaredMode(spec, "driftPolicy")
	if err != nil {
		return "", err
	}
	policy.DriftPolicy = mode
	if value, found := spec["openBaoNamespace"]; found {
		ns, ok := value.(string)
		if !ok {
			return "", &ProjectionError{Code: CodeInvalidInput}
		}
		if !evidence.ValidOpenBaoNamespace(ns) {
			base, slash := strings.CutSuffix(ns, "/")
			if !slash || base == "" || !evidence.ValidOpenBaoNamespace(base) || len(ns) > evidence.MaxNameLength {
				return "", &ProjectionError{Code: CodeInvalidInput}
			}
			reason = evidence.UnsupportedOpenBaoNamespace
		}
		policy.OpenBaoNamespace = ns
	}
	ref, _ := objectAt(spec, "connectionRef")
	if !onlyConfigFields(ref, "kind", "name") {
		return "", &ProjectionError{Code: CodeInvalidInput}
	}
	if required(ref, "kind") == "ClusterOpenBaoConnection" && evidence.ValidConfigName(required(ref, "name")) {
		return evidence.UnsupportedConnectionRef, nil
	}
	policy.ConnectionName, err = configConnectionName(spec)
	return reason, err
}

// ProjectConfigConnection selects only the namespaced connection identity, mode and sync status.
func ProjectConfigConnection(raw []byte, options ProjectionOptions) (evidence.ConfigConnection, error) {
	connection, rejected, err := configConnectionRow(raw, options)
	if rejected != nil {
		return evidence.ConfigConnection{}, &ProjectionError{Code: CodeUnsupportedContract}
	}
	return connection, err
}

func configConnectionRow(raw []byte, options ProjectionOptions) (evidence.ConfigConnection, *evidence.ConfigRejection, error) {
	object, resource, err := configResource(raw, options, "OpenBaoConnection")
	if err != nil {
		return evidence.ConfigConnection{}, nil, err
	}
	spec, state := objectAt(object, "spec")
	mode, reason, err := declaredMode(spec, "defaultDriftPolicy")
	cluster := text(object, true, "status", "clusterID")
	if state != evidence.ObjectReported || err != nil || cluster.State == evidence.ValueInvalid ||
		(cluster.Value != nil && !evidence.ValidConfigID(*cluster.Value)) {
		return evidence.ConfigConnection{}, nil, &ProjectionError{Code: CodeInvalidInput}
	}
	if reason != "" {
		return evidence.ConfigConnection{}, &evidence.ConfigRejection{Reference: resource.Reference, Reason: reason}, nil
	}
	return evidence.ConfigConnection{
		ConfigResource:     resource,
		DefaultDriftPolicy: mode,
		ClusterID:          required(object, "status", "clusterID"),
	}, nil, nil
}

func declaredMode(spec map[string]any, key string) (evidence.DriftPolicy, evidence.ConfigRejectionReason, error) {
	mode, ok := configMode(spec, key)
	if ok {
		return mode, "", nil
	}
	if evidence.ValidConfigID(required(spec, key)) {
		return "", evidence.UnsupportedDriftPolicy, nil
	}
	return "", "", &ProjectionError{Code: CodeInvalidInput}
}

func configResource(raw []byte, options ProjectionOptions, kind string) (map[string]any, evidence.ConfigResource, error) {
	object, ref, err := projectResource(raw, options, kind)
	if err != nil {
		return nil, evidence.ConfigResource{}, err
	}
	if values, _ := field(object, "status", "conditions"); values != nil {
		if items, ok := values.([]any); ok && len(items) > options.Limits.MaxConditions {
			return nil, evidence.ConfigResource{}, &ProjectionError{Code: CodeProjectionLimit}
		}
	}
	conditions := projectConditions(object, options.Limits.MaxConditions, "status", "conditions")
	paused := annotation(object, "config.kubebao.org/paused")
	deleting := configTimestamp(object, "metadata", "deletionTimestamp")
	lastSync := configTimestamp(object, "status", "lastSyncTime")
	if !evidence.ValidConfigID(ref.Identity.UID) || !evidence.ValidConfigName(ref.Identity.Name) ||
		!evidence.ValidConfigNamespace(ref.Identity.Namespace) ||
		conditions.State == evidence.ValueInvalid ||
		paused.State == evidence.ValueInvalid || deleting.State == evidence.ValueInvalid || lastSync.State == evidence.ValueInvalid ||
		(paused.Value != nil && *paused.Value != "true" && *paused.Value != "false") {
		return nil, evidence.ConfigResource{}, &ProjectionError{Code: CodeInvalidInput}
	}
	resource := evidence.ConfigResource{
		Reference:          ref,
		Generation:         integer(object, "metadata", "generation"),
		ObservedGeneration: integer(object, "status", "observedGeneration"),
		ReadyGeneration:    evidence.Integer{State: evidence.ValueUnknown},
		StalledGeneration:  evidence.Integer{State: evidence.ValueUnknown},
		LastSyncTime:       lastSync,
		Paused:             paused.Value != nil && *paused.Value == "true",
		Deleting:           deleting.Value != nil,
	}
	if resource.Generation.State == evidence.ValueInvalid || resource.ObservedGeneration.State == evidence.ValueInvalid {
		return nil, evidence.ConfigResource{}, &ProjectionError{Code: CodeInvalidInput}
	}
	resource.Problem, err = configProblem(object)
	if err != nil {
		return nil, evidence.ConfigResource{}, err
	}
	for _, condition := range conditions.Values {
		switch condition.Type {
		case "Stalled":
			resource.Stalled, resource.StalledGeneration = condition.Status, condition.ObservedGeneration
		case "Ready":
			resource.Ready, resource.ReadyGeneration = condition.Status, condition.ObservedGeneration
			if condition.Reason.Value != nil {
				switch *condition.Reason.Value {
				case "Synced", "LoggedIn", "DriftDetected", "Conflict", "Paused", "LoginFailed", "ConnectionFailed",
					"RequestFailed", "DeletionFailed", "DriftAfterWrite", "ReferenceNotFound",
					"Reconciling", "Applying", "VerificationPending", "VerificationFailed", "InitialComparisonFailed",
					"EnforcementHeld":
					resource.ReadyReason = *condition.Reason.Value
				}
			}
		}
	}
	return object, resource, nil
}

func configMode(object map[string]any, key string) (evidence.DriftPolicy, bool) {
	value := enumText(object, []string{"Observe", "Enforce"}, key)
	if value.Value == nil {
		return "", value.State == evidence.ValueUnknown
	}
	return evidence.DriftPolicy(*value.Value), true
}

func configComparison(raw map[string]any, limit int) *evidence.PolicyComparison {
	if !onlyConfigFields(raw, "action", "differingFields", "unverifiedFields", "effectiveDriftPolicy",
		"connectionUID", "connectionGeneration", "clusterID", "openBaoNamespace", "path") {
		return nil
	}
	mode, _ := configMode(raw, "effectiveDriftPolicy")
	namespace, ok := raw["openBaoNamespace"].(string)
	c := &evidence.PolicyComparison{
		Action:               evidence.PolicyAction(required(raw, "action")),
		DifferingFields:      configFields(raw["differingFields"], limit, "policy"),
		UnverifiedFields:     configFields(raw["unverifiedFields"], limit, "policy", "password", "dataFrom"),
		EffectiveDriftPolicy: mode,
		ConnectionUID:        required(raw, "connectionUID"),
		ConnectionGeneration: integer(raw, "connectionGeneration"),
		ClusterID:            required(raw, "clusterID"),
		OpenBaoNamespace:     namespace,
		Path:                 required(raw, "path"),
	}
	if !ok || c.ConnectionGeneration.Value == nil || *c.ConnectionGeneration.Value <= 0 ||
		!evidence.ValidOpenBaoNamespace(namespace) || !canonicalPolicyPath(c.Path) ||
		!evidence.ValidConfigID(c.ConnectionUID) || !evidence.ValidConfigID(c.ClusterID) ||
		c.DifferingFields == nil || c.UnverifiedFields == nil || mode == "" {
		return nil
	}
	switch c.Action {
	case evidence.PolicyNone, evidence.PolicyCreate, evidence.PolicyUpdate:
		return c
	default:
		return nil
	}
}

func configFields(raw any, limit int, approved ...string) []string {
	items, ok := raw.([]any)
	if !ok || len(items) > limit || len(items) > len(approved) {
		return nil
	}
	fields := []string{}
	for _, item := range items {
		name, ok := item.(string)
		if !ok || !slices.Contains(approved, name) || slices.Contains(fields, name) {
			return nil
		}
		fields = append(fields, name)
	}
	slices.Sort(fields)
	return fields
}
