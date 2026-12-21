package diagnose

import (
	"strings"

	"github.com/kubebao/openbao-operator-client/evidence"
)

// ConfigModeSource identifies which drift policy declaration applies.
type ConfigModeSource string

const (
	// ModeResource means the policy overrides the connection's default.
	ModeResource ConfigModeSource = "resource"
	// ModeConnection means the connection declares the default.
	ModeConnection ConfigModeSource = "connection"
	// ModeDefault means neither resource declares a mode and the operator uses Enforce.
	ModeDefault ConfigModeSource = "operator_default"
	// ModeUnknown means the available declarations do not establish the mode.
	ModeUnknown ConfigModeSource = "unknown"
)

// ConfigInspection describes declarations and reported facts for one resource.
// It cannot confirm that a policy matches the remote target. Use CheckPolicy for that assertion.
type ConfigInspection struct {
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
	if inspection.Generation != evidence.GenerationCurrent || inspection.ReadyGeneration != evidence.GenerationCurrent {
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
	if connection.Ready == evidence.ConditionFalse && (!connection.Paused || connection.ReadyReason != "Paused") {
		inspection.Findings = append(inspection.Findings, *referencedFinding(connection.Reference, RuleConfigConnection, SeverityError,
			"The operator reported that the connection is not ready.", conditionField("Ready")))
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
// A nil connection leaves the source of an inherited drift policy unknown.
func InspectPolicy(policy evidence.ConfigPolicy, connection *evidence.ConfigConnection, options ConfigOptions) ConfigInspection {
	inspection := inspectConfig(policy.ConfigResource, "OpenBaoPolicy", "policy", options)
	if PolicyBinding(policy, policy.ConnectionName) != "" {
		if configReference(policy.Reference, "OpenBaoPolicy") {
			inspection.Missing = append(inspection.Missing, "policy_invalid")
		}
		return inspection
	}
	if connection != nil {
		if reason := connectionBinding(policy, *connection); reason != "" {
			inspection.Missing = append(inspection.Missing, reason)
			connection = nil
		}
	}
	inspection.Mode, inspection.ModeSource = configMode(policy.DriftPolicy, connection)
	if inspection.ModeSource == ModeUnknown {
		inspection.Missing = append(inspection.Missing, "mode_unconfirmed")
	}
	if inspection.Mode == evidence.Observe && policy.DeletionPolicy == "Delete" {
		inspection.Findings = append(inspection.Findings, *referencedFinding(policy.Reference, RuleConfigPrune, SeverityWarning,
			"Removing this Observe policy requests deletion of the remote policy.", "spec.deletionPolicy"))
	}
	if policy.Ready == evidence.ConditionFalse && (!policy.Paused || policy.ReadyReason != "Paused") {
		inspection.Findings = append(inspection.Findings, policyFinding(policy))
	}
	if report := reportedComparison(policy, inspection.Mode); report.State == ConfigUnknown || report.State == ConfigUnverified {
		inspection.Missing = append(inspection.Missing, report.Reason)
	}
	return inspection
}

func policyFinding(policy evidence.ConfigPolicy) Finding {
	rule, severity, summary := RuleConfigPolicy, SeverityError, "The operator reported that the policy is not ready."
	switch policy.ReadyReason {
	case "DriftDetected":
		rule, severity, summary = RuleConfigDrift, SeverityWarning, "The operator reported policy drift."
	case "Conflict":
		summary = "The operator reported a conflict for the policy target."
	case "RequestFailed":
		summary = "The operator reported a failed OpenBao request."
	case "ConnectionFailed":
		summary = "The operator could not use the referenced connection."
	case "DriftAfterWrite":
		summary = "The operator reported a difference after writing the policy."
	}
	return *referencedFinding(policy.Reference, rule, severity, summary, conditionField("Ready"))
}
