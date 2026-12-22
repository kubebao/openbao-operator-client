package adapter

import (
	"slices"

	"github.com/kubebao/openbao-operator-client/evidence"
)

// ProjectConfigPolicyList projects one OpenBaoPolicyList page without retaining policy documents.
func ProjectConfigPolicyList(raw []byte, options ProjectionOptions) (Page[evidence.ConfigPolicy], error) {
	return projectList(raw, options, "OpenBaoPolicy", ProjectConfigPolicy)
}

// ProjectConfigConnectionList projects one namespaced OpenBaoConnectionList page without login settings.
func ProjectConfigConnectionList(raw []byte, options ProjectionOptions) (Page[evidence.ConfigConnection], error) {
	return projectList(raw, options, "OpenBaoConnection", ProjectConfigConnection)
}

// ProjectConfigPolicy selects an OpenBaoPolicy target and the operator's structured comparison.
// Neither the HCL document nor condition messages enter the projection.
func ProjectConfigPolicy(raw []byte, options ProjectionOptions) (evidence.ConfigPolicy, error) {
	object, resource, err := configResource(raw, options, "OpenBaoPolicy")
	if err != nil {
		return evidence.ConfigPolicy{}, err
	}
	spec, _ := objectAt(object, "spec")
	connection, err := configConnectionName(spec)
	if err != nil {
		return evidence.ConfigPolicy{}, err
	}
	policy := evidence.ConfigPolicy{
		ConfigResource: resource,
		ConnectionName: connection,
		PolicyName:     resource.Reference.Identity.Name,
		DeletionPolicy: required(spec, "deletionPolicy"),
	}
	if _, found := spec["name"]; found {
		policy.PolicyName = required(spec, "name")
	}
	if _, found := spec["openBaoNamespace"]; found {
		namespace, ok := spec["openBaoNamespace"].(string)
		if !ok || !evidence.ValidOpenBaoNamespace(namespace) {
			return evidence.ConfigPolicy{}, &ProjectionError{Code: CodeInvalidInput}
		}
		policy.OpenBaoNamespace = namespace
	}
	mode, ok := configMode(spec, "driftPolicy")
	if !ok || evidence.PolicyPath(policy.PolicyName) == "" ||
		(policy.DeletionPolicy != "Retain" && policy.DeletionPolicy != "Delete") {
		return evidence.ConfigPolicy{}, &ProjectionError{Code: CodeInvalidInput}
	}
	policy.DriftPolicy = mode
	comparison, state := objectAt(object, "status", "comparison")
	switch state {
	case evidence.ObjectAbsent, evidence.ObjectUnknown:
		return policy, nil
	case evidence.ObjectReported:
		policy.Comparison = configComparison(comparison, options.Limits.MaxEntries)
		if policy.Comparison != nil {
			return policy, nil
		}
	}
	return evidence.ConfigPolicy{}, &ProjectionError{Code: CodeInvalidInput}
}

// ProjectConfigConnection selects only the namespaced connection identity, mode and sync status.
func ProjectConfigConnection(raw []byte, options ProjectionOptions) (evidence.ConfigConnection, error) {
	object, resource, err := configResource(raw, options, "OpenBaoConnection")
	if err != nil {
		return evidence.ConfigConnection{}, err
	}
	spec, state := objectAt(object, "spec")
	mode, ok := configMode(spec, "defaultDriftPolicy")
	cluster := text(object, true, "status", "clusterID")
	if state != evidence.ObjectReported || !ok || cluster.State == evidence.ValueInvalid ||
		(cluster.Value != nil && !evidence.ValidConfigID(*cluster.Value)) {
		return evidence.ConfigConnection{}, &ProjectionError{Code: CodeInvalidInput}
	}
	return evidence.ConfigConnection{
		ConfigResource:     resource,
		DefaultDriftPolicy: mode,
		ClusterID:          required(object, "status", "clusterID"),
	}, nil
}

func configResource(raw []byte, options ProjectionOptions, kind string) (map[string]any, evidence.ConfigResource, error) {
	object, ref, err := projectResource(raw, options, kind)
	if err != nil {
		return nil, evidence.ConfigResource{}, err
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
		LastSyncTime:       lastSync,
		Paused:             paused.Value != nil && *paused.Value == "true",
		Deleting:           deleting.Value != nil,
	}
	for _, condition := range conditions.Values {
		if condition.Type == "Ready" {
			resource.Ready, resource.ReadyGeneration = condition.Status, condition.ObservedGeneration
			if condition.Reason.Value != nil {
				switch *condition.Reason.Value {
				case "Synced", "LoggedIn", "DriftDetected", "Conflict", "Paused", "LoginFailed", "ConnectionFailed",
					"RequestFailed", "DeletionFailed", "DriftAfterWrite", "ReferenceNotFound":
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
	if !ok || !evidence.ValidOpenBaoNamespace(namespace) || !canonicalPolicyPath(c.Path) ||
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
