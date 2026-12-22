package adapter

import "github.com/kubebao/openbao-operator-client/evidence"

func configProblem(object map[string]any) (*evidence.ConfigProblem, error) {
	raw, state := objectAt(object, "status", "problem")
	if state == evidence.ObjectAbsent || state == evidence.ObjectUnknown {
		return nil, nil
	}
	problem := evidence.ConfigProblem{
		Source: evidence.ConfigProblemSource(required(raw, "source")),
		Stage:  evidence.ConfigProblemStage(required(raw, "stage")),
		Code:   evidence.ConfigProblemCode(required(raw, "code")),
	}
	if state != evidence.ObjectReported || !onlyConfigFields(raw, "source", "stage", "code") || !problem.Valid() {
		return nil, &ProjectionError{Code: CodeInvalidInput}
	}
	return &problem, nil
}

func projectPolicyStatus(object map[string]any, policy *evidence.ConfigPolicy) error {
	start := configTimestamp(object, "status", "readStartedAt")
	if start.State == evidence.ValueInvalid || start.Value != nil &&
		(policy.Comparison == nil || policy.LastSyncTime.Value == nil || start.Value.After(*policy.LastSyncTime.Value)) {
		return &ProjectionError{Code: CodeInvalidInput}
	}
	policy.ReadStartedAt = start
	raw, state := objectAt(object, "status", "lastWrite")
	if state == evidence.ObjectAbsent || state == evidence.ObjectUnknown {
		return nil
	}
	if state != evidence.ObjectReported || !onlyConfigFields(raw, "acknowledgedAt", "generation", "action",
		"connectionUID", "connectionGeneration", "clusterID", "openBaoNamespace", "path") {
		return &ProjectionError{Code: CodeInvalidInput}
	}
	at := configTimestamp(raw, "acknowledgedAt")
	generation, connection := integer(raw, "generation"), integer(raw, "connectionGeneration")
	namespace, ok := raw["openBaoNamespace"].(string)
	if !ok || at.Value == nil || generation.Value == nil || connection.Value == nil {
		return &ProjectionError{Code: CodeInvalidInput}
	}
	write := &evidence.PolicyWrite{
		AcknowledgedAt: *at.Value, Generation: *generation.Value, Action: evidence.PolicyAction(required(raw, "action")),
		ConnectionUID: required(raw, "connectionUID"), ConnectionGeneration: *connection.Value,
		ClusterID: required(raw, "clusterID"), OpenBaoNamespace: namespace, Path: required(raw, "path"),
	}
	if !write.Valid() || policy.Generation.Value != nil && write.Generation > *policy.Generation.Value {
		return &ProjectionError{Code: CodeInvalidInput}
	}
	policy.LastWrite = write
	return nil
}
