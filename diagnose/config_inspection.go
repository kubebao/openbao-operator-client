package diagnose

import (
	"strings"
	"time"

	"github.com/kubebao/openbao-operator-client/evidence"
)

// ConfigModeSource identifies which drift policy declaration applies.
type ConfigModeSource string

const (
	// ModeResource means the policy declares its own mode.
	ModeResource ConfigModeSource = "resource"
	// ModeConnection means the connection declares the default.
	ModeConnection ConfigModeSource = "connection"
	// ModeDefault describes a connection with no declared default.
	ModeDefault ConfigModeSource = "operator_default"
	// ModeUnknown means the available declarations do not establish the mode.
	ModeUnknown ConfigModeSource = "unknown"
)

// ConfigInspection describes declarations and reported facts for one resource.
// It cannot confirm that a policy matches the remote target. Use CheckPolicy for that assertion.
type ConfigInspection struct {
	// ObservationAge measures time since the reported sync, even if a later read failed.
	ObservationAge *time.Duration `json:"observationAge,omitempty"`
	// Problem requires both status and Ready to acknowledge the current generation.
	Problem *evidence.ConfigProblem `json:"problem,omitempty"`
	// InheritsMode remains false. Guarded policies require their own mode.
	InheritsMode    bool                     `json:"inheritsMode,omitempty"`
	Mode            evidence.DriftPolicy     `json:"mode,omitempty"`
	ModeSource      ConfigModeSource         `json:"modeSource"`
	Generation      evidence.GenerationState `json:"generation"`
	ReadyGeneration evidence.GenerationState `json:"readyGeneration"`
	Freshness       evidence.Freshness       `json:"freshness"`
	Findings        []Finding                `json:"findings"`
	Missing         []string                 `json:"missing"`
}

func configReference(ref evidence.Reference, kind string) bool {
	id := ref.Identity
	return ref.Validate() == nil && ref.APIVersion == "config.kubebao.org/v1alpha1" && id.Kind == kind &&
		evidence.ValidConfigName(id.Name) && evidence.ValidConfigNamespace(id.Namespace) && evidence.ValidConfigID(id.UID)
}

// PolicyBinding checks the declared namespaced reference before a caller fetches a connection.
// Only an empty reason permits the GET of the supplied name in the policy's namespace.
func PolicyBinding(policy evidence.ConfigPolicy, connectionName string) string {
	switch {
	case connectionName == "":
		return "connection_not_selected"
	case !configReference(policy.Reference, "OpenBaoPolicy") || !evidence.ValidConfigName(policy.ConnectionName) ||
		!evidence.ValidOpenBaoNamespace(policy.OpenBaoNamespace) || evidence.PolicyPath(policy.PolicyName) == "" ||
		strings.EqualFold(policy.PolicyName, "root") || (policy.DeletionPolicy != "Retain" && policy.DeletionPolicy != "Delete"):
		return "policy_invalid"
	case policy.ConnectionName != connectionName:
		return "connection_name_mismatch"
	default:
		return ""
	}
}

func configMode(override evidence.DriftPolicy, connection *evidence.ConfigConnection) (evidence.DriftPolicy, ConfigModeSource) {
	switch override {
	case evidence.Observe, evidence.Enforce:
		return override, ModeResource
	case "":
		if connection != nil {
			switch connection.DefaultDriftPolicy {
			case evidence.Observe, evidence.Enforce:
				return connection.DefaultDriftPolicy, ModeConnection
			case "":
				return evidence.Enforce, ModeDefault
			}
		}
	}
	return "", ModeUnknown
}

func inspectConfig(r evidence.ConfigResource, kind, label string, options ConfigOptions) ConfigInspection {
	inspection := ConfigInspection{
		ModeSource: ModeUnknown, Generation: r.Acknowledgement(), ReadyGeneration: r.ReadyAcknowledgement(),
		Freshness: evidence.FreshnessInvalid, Findings: []Finding{}, Missing: []string{},
	}
	if !configReference(r.Reference, kind) {
		inspection.Missing = append(inspection.Missing, label+"_invalid")
		return inspection
	}
	collected := *r.Reference.CollectedAt.Value
	inspection.Freshness = evidence.AssessFreshness(evidence.Interval{StartedAt: collected, CompletedAt: collected},
		collected, r.LastSyncTime, options.ReferenceTime, options.MaxAge)
	if inspection.Freshness == evidence.FreshnessFresh || inspection.Freshness == evidence.FreshnessStale {
		inspection.ObservationAge = new(options.ReferenceTime.Sub(*r.LastSyncTime.Value))
	}
	if currentConfig(r) && r.Problem != nil && r.Problem.Valid() {
		inspection.Problem = new(*r.Problem)
	}
	if !currentConfig(r) || r.Stalled == evidence.ConditionTrue && !stalled(r) {
		inspection.Missing = append(inspection.Missing, label+"_generation_unconfirmed")
	}
	if inspection.Freshness != evidence.FreshnessFresh {
		inspection.Missing = append(inspection.Missing, label+"_sync_"+string(inspection.Freshness))
	}
	if r.Ready != evidence.ConditionTrue && r.Ready != evidence.ConditionFalse {
		inspection.Missing = append(inspection.Missing, label+"_ready_unknown")
	}
	if r.Paused {
		inspection.Findings = append(inspection.Findings, *referencedFinding(r.Reference, RuleConfigPaused, SeverityWarning,
			"The config pause annotation was set during collection.", "metadata.annotations[config.kubebao.org/paused]"))
	}
	if r.Deleting {
		inspection.Findings = append(inspection.Findings, *referencedFinding(r.Reference, RuleConfigDeleting, SeverityWarning,
			"Kubernetes has started deleting this resource.", "metadata.deletionTimestamp"))
	}
	return inspection
}

// InspectConnection reports the selected connection's default and status.
// A failed connection check does not identify a failed credential.
func InspectConnection(connection evidence.ConfigConnection, options ConfigOptions) ConfigInspection {
	inspection := inspectConfig(connection.ConfigResource, "OpenBaoConnection", "connection", options)
	if !configReference(connection.Reference, "OpenBaoConnection") {
		return inspection
	}
	inspection.Mode, inspection.ModeSource = configMode("", &connection)
	if inspection.ModeSource == ModeUnknown {
		inspection.Missing = append(inspection.Missing, "mode_unconfirmed")
	}
	// Removing the annotation does not immediately clear the operator's last
	// Ready=False/Paused report. Keep that negative condition visible.
	if connectionFailure(connection) && (!connection.Paused || connection.ReadyReason != "Paused") {
		summary := "The operator reported that the connection is not ready."
		switch connection.ReadyReason {
		case "LoginFailed":
			summary = "The operator reported a failed login."
		case "Paused":
			summary = "The operator last reported a pause. The annotation is absent and recovery is unconfirmed."
		}
		inspection.Findings = append(inspection.Findings, configFailureFinding(connection.ConfigResource, RuleConfigConnection, summary))
	}
	if connection.Ready == evidence.ConditionTrue {
		if connection.ReadyReason != "LoggedIn" {
			inspection.Missing = append(inspection.Missing, "connection_not_ready")
		}
		if !evidence.ValidConfigID(connection.ClusterID) {
			inspection.Missing = append(inspection.Missing, "cluster_id_missing")
		}
	}
	return inspection
}

// InspectPolicy inspects the policy alone or with a caller-selected connection.
// A connection can corroborate a binding. Only the policy declares its mode.
func InspectPolicy(policy evidence.ConfigPolicy, connection *evidence.ConfigConnection, options ConfigOptions) ConfigInspection {
	inspection := inspectConfig(policy.ConfigResource, "OpenBaoPolicy", "policy", options)
	if PolicyBinding(policy, policy.ConnectionName) != "" {
		if configReference(policy.Reference, "OpenBaoPolicy") {
			inspection.Missing = append(inspection.Missing, "policy_invalid")
		}
		return inspection
	}
	if reason := policyTimingIssue(policy); reason != "" && inspection.Freshness != evidence.FreshnessInconsistent {
		inspection.Missing = append(inspection.Missing, reason)
	}
	if connection != nil {
		if reason := connectionBinding(policy, *connection); reason != "" {
			inspection.Missing = append(inspection.Missing, reason)
			connection = nil
		}
	}
	inspection.Mode, inspection.ModeSource = configMode(policy.DriftPolicy, nil)
	if inspection.ModeSource == ModeUnknown {
		inspection.Missing = append(inspection.Missing, "mode_unconfirmed")
	}
	if policy.DeletionPolicy != "Retain" {
		inspection.Missing = append(inspection.Missing, "retention_unconfirmed")
		inspection.Findings = append(inspection.Findings, *referencedFinding(policy.Reference, RuleConfigPrune, SeverityWarning,
			"The policy requests deletion. Guarded policies require Retain.", "spec.deletionPolicy"))
	}
	if reason := enforcementIssue(policy, connection, options); reason != "" && reason != "mode_unconfirmed" {
		inspection.Missing = append(inspection.Missing, reason)
	}
	if policy.Enforcement == nil && policy.EnforcementIssue == "" && policy.DriftPolicy == evidence.Enforce &&
		policy.InitialSyncPolicy == "" {
		inspection.Missing = append(inspection.Missing, "enforcement_missing")
	}
	if reportedHold(policy) {
		inspection.Findings = append(inspection.Findings, *referencedFinding(policy.Reference, RuleConfigHold, SeverityError,
			"The operator reported an enforcement hold ("+string(policy.Enforcement.Reason)+"). Review the policy in Observe.",
			"status.enforcement.state", "status.enforcement.reason"))
	}
	if (currentConfig(policy.ConfigResource) && policy.Ready == evidence.ConditionFalse || policyFailure(policy) != "") &&
		(!policy.Paused || policy.ReadyReason != "Paused") {
		inspection.Findings = append(inspection.Findings, policyFinding(policy))
	}
	inspectComparison(policy, &inspection)
	return inspection
}

func inspectComparison(policy evidence.ConfigPolicy, inspection *ConfigInspection) {
	report := reportedComparison(policy, inspection.Mode)
	// Ready=False on a hold describes the guard. The independent comparison
	// can still report a match or a difference.
	if reportedHold(policy) && (report.Reason == "comparison_inconsistent" || report.State == ConfigChanges) {
		if policyDifference(*policy.Comparison) {
			inspection.Findings = append(inspection.Findings, *referencedFinding(policy.Reference, RuleConfigDrift, SeverityWarning,
				"The operator reported a policy difference.", "status.comparison.action"))
			return
		}
		if policy.Comparison.Action == evidence.PolicyNone && len(policy.Comparison.DifferingFields) == 0 {
			return
		}
	}
	if report.State == ConfigUnknown || report.State == ConfigUnverified {
		inspection.Missing = append(inspection.Missing, report.Reason)
	}
}

func policyFinding(policy evidence.ConfigPolicy) Finding {
	summary := "The operator reported that the policy is not ready."
	switch policy.ReadyReason {
	case "DriftDetected":
		if !reportedHold(policy) && policyFailure(policy) == "" {
			return *referencedFinding(policy.Reference, RuleConfigDrift, SeverityWarning,
				"The operator reported policy drift.", conditionField("Ready"))
		}
	case "Conflict":
		summary = "The operator reported a conflict for the policy target."
	case "RequestFailed":
		summary = "The operator reported a failed request."
	case "ConnectionFailed":
		summary = "The operator could not use the referenced connection."
	case "DriftAfterWrite":
		summary = "The operator reported a difference after writing the policy."
	case "VerificationFailed":
		summary = "The operator could not verify the write. The resulting policy is unknown."
	case "InitialComparisonFailed":
		summary = "The operator could not complete the initial comparison."
	case "Paused":
		summary = "The operator last reported a pause. The annotation is absent and recovery is unconfirmed."
	}
	return configFailureFinding(policy.ConfigResource, RuleConfigPolicy, summary)
}

func configProblemText(p *evidence.ConfigProblem) string {
	return string(p.Source) + " / " + string(p.Stage) + " / " + string(p.Code)
}

func configFailureFinding(resource evidence.ConfigResource, rule RuleID, summary string) Finding {
	fields := []string{conditionField("Ready")}
	if currentConfig(resource) && resource.Problem != nil && resource.Problem.Valid() {
		summary = "The operator reported " + configProblemText(resource.Problem) + "."
		fields = append(fields, "status.problem")
	} else if stalled(resource) {
		summary = "The operator reported stalled reconciliation."
		fields = []string{conditionField("Stalled")}
	}
	return *referencedFinding(resource.Reference, rule, SeverityError, summary, fields...)
}
