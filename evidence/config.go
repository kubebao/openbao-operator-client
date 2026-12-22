package evidence

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// ConfigInventory describes the selected export. Exclusions retain counts only.
type ConfigInventory struct {
	SourceClusterID  string          `json:"sourceClusterID"`
	ExportedAt       time.Time       `json:"exportedAt"`
	OpenBaoNamespace string          `json:"openBaoNamespace"`
	Policy           string          `json:"policy"`
	ConnectionName   string          `json:"connectionName"`
	Complete         bool            `json:"complete"`
	Items            []PolicyMapping `json:"items"`
	Skipped          int             `json:"skipped"`
	Omissions        int             `json:"omissions"`
	FailedReads      int             `json:"failedReads"`
}

// PolicyMapping binds a remote ACL path to one Kubernetes OpenBaoPolicy name.
type PolicyMapping struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Path      string `json:"path"`
}

var (
	exportIdentifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
	configLabel      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
)

// ValidConfigName checks a Kubernetes resource name used in a config selection.
func ValidConfigName(name string) bool {
	if len(name) > MaxNameLength {
		return false
	}
	for part := range strings.SplitSeq(name, ".") {
		if !configLabel.MatchString(part) {
			return false
		}
	}
	return true
}

// ValidConfigNamespace checks the Kubernetes namespace of a config selection.
func ValidConfigNamespace(namespace string) bool {
	return len(namespace) <= 63 && configLabel.MatchString(namespace)
}

// ValidConfigID checks the bounded identifier format for config UIDs and OpenBao cluster IDs.
func ValidConfigID(id string) bool {
	return exportIdentifier.MatchString(id)
}

// PolicyPath returns the canonical ACL path or an empty string for an invalid policy name.
func PolicyPath(name string) string {
	if !exportIdentifier.MatchString(name) {
		return ""
	}
	return "sys/policies/acl/" + strings.ToLower(name)
}

// ValidOpenBaoNamespace accepts the root or a bounded path of unambiguous namespace components.
func ValidOpenBaoNamespace(namespace string) bool {
	if namespace == "" {
		return true
	}
	if !ValidText(namespace, MaxNameLength) {
		return false
	}
	for part := range strings.SplitSeq(namespace, "/") {
		if !exportIdentifier.MatchString(part) {
			return false
		}
	}
	return true
}

// SelectedPolicy returns the only mapping when the export covers the selected path without exclusions.
func (i ConfigInventory) SelectedPolicy() (PolicyMapping, bool) {
	if !i.Complete || len(i.Items) != 1 || strings.EqualFold(i.Policy, "root") ||
		i.Skipped != 0 || i.Omissions != 0 || i.FailedReads != 0 ||
		!exportIdentifier.MatchString(i.SourceClusterID) || !validInstant(i.ExportedAt) ||
		!ValidOpenBaoNamespace(i.OpenBaoNamespace) || !ValidConfigName(i.ConnectionName) {
		return PolicyMapping{}, false
	}
	item := i.Items[0]
	return item, ValidConfigName(item.Name) && ValidConfigNamespace(item.Namespace) &&
		item.Path != "" && item.Path == PolicyPath(i.Policy)
}

// ConfigResource contains the independent status and Ready acknowledgements for a config object.
type ConfigResource struct {
	Reference          Reference       `json:"reference"`
	Generation         Integer         `json:"generation"`
	ObservedGeneration Integer         `json:"observedGeneration"`
	Ready              ConditionStatus `json:"ready,omitempty"`
	ReadyReason        string          `json:"readyReason,omitempty"`
	ReadyGeneration    Integer         `json:"readyGeneration"`
	Stalled            ConditionStatus `json:"stalled,omitempty"`
	StalledGeneration  Integer         `json:"stalledGeneration"`
	Problem            *ConfigProblem  `json:"problem,omitempty"`
	LastSyncTime       Timestamp       `json:"lastSyncTime"`
	Paused             bool            `json:"paused"`
	Deleting           bool            `json:"deleting"`
}

// Acknowledgement compares the observed generation with the current resource generation.
func (r ConfigResource) Acknowledgement() GenerationState {
	return compareGenerationFields(r.Generation, r.ObservedGeneration)
}

// ReadyAcknowledgement compares the Ready condition's own generation with the resource generation.
func (r ConfigResource) ReadyAcknowledgement() GenerationState {
	return compareGenerationFields(r.Generation, r.ReadyGeneration)
}

// DriftPolicy is the config operator's mode for handling remote differences.
type DriftPolicy string

const (
	// Observe reports remote differences.
	Observe DriftPolicy = "Observe"
	// Enforce corrects remote differences.
	Enforce DriftPolicy = "Enforce"
)

// ConfigConnection excludes the address, authentication settings and trust material.
type ConfigConnection struct {
	ConfigResource
	ClusterID          string      `json:"clusterID"`
	DefaultDriftPolicy DriftPolicy `json:"defaultDriftPolicy,omitempty"`
}

// ConfigPolicy contains the public target and comparison without the policy document.
type ConfigPolicy struct {
	ConfigResource
	ConnectionName    string             `json:"connectionName"`
	OpenBaoNamespace  string             `json:"openBaoNamespace"`
	PolicyName        string             `json:"policyName"`
	DriftPolicy       DriftPolicy        `json:"driftPolicy,omitempty"`
	InitialSyncPolicy InitialSyncPolicy  `json:"initialSyncPolicy,omitempty"`
	Enforcement       *PolicyEnforcement `json:"enforcement,omitempty"`
	EnforcementIssue  EnforcementIssue   `json:"enforcementIssue,omitempty"`
	DeletionPolicy    string             `json:"deletionPolicy"`
	ReadStartedAt     Timestamp          `json:"readStartedAt"`
	LastWrite         *PolicyWrite       `json:"lastWrite,omitempty"`
	Comparison        *PolicyComparison  `json:"comparison,omitempty"`
}

// PolicyAction is the operator's predicted remote action under enforcement.
type PolicyAction string

const (
	// PolicyNone reports no pending write.
	PolicyNone PolicyAction = "None"
	// PolicyCreate reports a missing remote policy.
	PolicyCreate PolicyAction = "Create"
	// PolicyUpdate reports a differing remote policy.
	PolicyUpdate PolicyAction = "Update"
)

// PolicyComparison is the operator's structured comparison. Both field lists must be present.
type PolicyComparison struct {
	Action               PolicyAction `json:"action"`
	DifferingFields      []string     `json:"differingFields"`
	UnverifiedFields     []string     `json:"unverifiedFields"`
	EffectiveDriftPolicy DriftPolicy  `json:"effectiveDriftPolicy"`
	ConnectionUID        string       `json:"connectionUID"`
	ConnectionGeneration Integer      `json:"connectionGeneration"`
	ClusterID            string       `json:"clusterID"`
	OpenBaoNamespace     string       `json:"openBaoNamespace"`
	Path                 string       `json:"path"`
}

// ConfigProblemSource identifies the system involved in an operator-reported failure.
type ConfigProblemSource string

// ConfigProblemStage identifies the failed reconciliation step.
type ConfigProblemStage string

// ConfigProblemCode identifies the reported cause without provider text.
type ConfigProblemCode string

// ConfigProblem reports an operator failure. Collection outcomes describe the client's Kubernetes reads separately.
type ConfigProblem struct {
	Source ConfigProblemSource `json:"source"`
	Stage  ConfigProblemStage  `json:"stage"`
	Code   ConfigProblemCode   `json:"code"`
}

// Valid checks the closed vocabulary of each field independently.
func (p ConfigProblem) Valid() bool {
	return slices.Contains([]ConfigProblemSource{"Kubernetes", "OpenBao", "Controller"}, p.Source) &&
		slices.Contains([]ConfigProblemStage{"Resolve", "Login", "Compare", "Write", "Verify", "Delete"}, p.Stage) &&
		slices.Contains([]ConfigProblemCode{
			"ConfigMapNotFound", "NotFound", "Forbidden", "Conflict", "ConnectionFailed",
			"IdentityUnavailable", "InvalidResponse", "RequestFailed", "Timeout", "Paused",
		}, p.Code)
}

// PolicyWrite records one acknowledgement with its original target. The target can differ
// from a later comparison. The receipt cannot establish current content or count writes.
type PolicyWrite struct {
	AcknowledgedAt       time.Time    `json:"acknowledgedAt"`
	Generation           int64        `json:"generation"`
	Action               PolicyAction `json:"action"`
	ConnectionUID        string       `json:"connectionUID"`
	ConnectionGeneration int64        `json:"connectionGeneration"`
	ClusterID            string       `json:"clusterID"`
	OpenBaoNamespace     string       `json:"openBaoNamespace"`
	Path                 string       `json:"path"`
}

// Valid checks the acknowledgement and its original binding independently of the current target.
func (w PolicyWrite) Valid() bool {
	return validInstant(w.AcknowledgedAt) && w.Generation > 0 && w.ConnectionGeneration > 0 &&
		(w.Action == PolicyCreate || w.Action == PolicyUpdate) && ValidConfigID(w.ConnectionUID) && ValidConfigID(w.ClusterID) &&
		ValidOpenBaoNamespace(w.OpenBaoNamespace) && w.Path != "" && w.Path == PolicyPath(strings.TrimPrefix(w.Path, "sys/policies/acl/"))
}
