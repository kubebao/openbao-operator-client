package evidence

import "strings"

// InitialSyncPolicy is the policy's declared condition for starting enforcement.
type InitialSyncPolicy string

const (
	// RequireAbsent restricts activation to an absent policy.
	RequireAbsent InitialSyncPolicy = "RequireAbsent"
	// RequireMatch restricts activation to an existing match.
	RequireMatch InitialSyncPolicy = "RequireMatch"
	// Reconcile selects a reviewed change to an existing policy.
	Reconcile InitialSyncPolicy = "Reconcile"
)

// Valid reports whether the choice is defined. Omission is separate from a choice.
func (p InitialSyncPolicy) Valid() bool {
	return p == RequireAbsent || p == RequireMatch || p == Reconcile
}

// EnforcementState is the operator's last durable decision.
type EnforcementState string

const (
	// EnforcementPending allows preliminary reads.
	EnforcementPending EnforcementState = "Pending"
	// EnforcementObserved records an observation without granting authority.
	EnforcementObserved EnforcementState = "Observed"
	// EnforcementChecking records an activation in progress.
	EnforcementChecking EnforcementState = "Checking"
	// EnforcementHeld requires a new review.
	EnforcementHeld EnforcementState = "Held"
	// EnforcementEstablished records activation. Verify continuity and the current comparison separately.
	EnforcementEstablished EnforcementState = "Established"
)

// EnforcementReason is a bounded reason paired with a reported decision.
type EnforcementReason string

// ValidReason checks the exact state and reason pair.
func (s EnforcementState) ValidReason(reason EnforcementReason) bool {
	switch s {
	case EnforcementPending:
		return reason == "ReadPending"
	case EnforcementObserved:
		return reason == "Compared"
	case EnforcementChecking:
		return reason == "Activating"
	case EnforcementEstablished:
		return reason == "Verified"
	case EnforcementHeld:
		switch reason {
		case "ReviewRequired", "ReviewExpired", "InputChanged", "BindingChanged", "GenerationGap",
			"Interrupted", "TargetOccupied", "TargetMissing", "TargetExpiring", "RevisionChanged",
			"ActionChanged", "UnsupportedResponse", "WriteFailed", "VerificationFailed":
			return true
		}
	}
	return false
}

// EnforcementIssue records a declaration or status projection gap without retaining the rejected value.
type EnforcementIssue string

const (
	// EnforcementInvalid identifies malformed or incomplete decision data.
	EnforcementInvalid EnforcementIssue = "enforcement_invalid"
	// EnforcementUnsupported identifies an unknown wire value or additional constraint.
	EnforcementUnsupported EnforcementIssue = "enforcement_unsupported"
)

// PolicyEnforcement records reported pins. A hold can retain an earlier binding.
// A single decision cannot establish a current match or permission to write.
type PolicyEnforcement struct {
	State                EnforcementState  `json:"state"`
	Reason               EnforcementReason `json:"reason"`
	InitialSyncPolicy    InitialSyncPolicy `json:"initialSyncPolicy,omitempty"`
	PolicyUID            string            `json:"policyUID"`
	ThroughGeneration    int64             `json:"throughGeneration"`
	ActivationGeneration int64             `json:"activationGeneration,omitempty"`
	EstablishedAt        Timestamp         `json:"establishedAt"`
	ConnectionKind       string            `json:"connectionKind"`
	ConnectionNamespace  string            `json:"connectionNamespace"`
	ConnectionName       string            `json:"connectionName"`
	ConnectionUID        string            `json:"connectionUID"`
	ConnectionGeneration int64             `json:"connectionGeneration"`
	ClusterID            string            `json:"clusterID"`
	OpenBaoNamespace     string            `json:"openBaoNamespace"`
	Path                 string            `json:"path"`
	ReviewStartedAt      Timestamp         `json:"reviewStartedAt"`
	ReviewAction         PolicyAction      `json:"reviewAction,omitempty"`
	Version              int64             `json:"version,omitempty"`
	ModifiedAt           Timestamp         `json:"modifiedAt"`
}

// ValidBinding checks the pinned identity without comparing it to the current target.
func (e PolicyEnforcement) ValidBinding() bool {
	scope := e.ConnectionKind == "OpenBaoConnection" && ValidConfigNamespace(e.ConnectionNamespace) ||
		e.ConnectionKind == "ClusterOpenBaoConnection" && e.ConnectionNamespace == ""
	return scope && ValidConfigName(e.ConnectionName) && ValidConfigID(e.ConnectionUID) &&
		e.ConnectionGeneration > 0 && ValidConfigID(e.PolicyUID) && e.PolicyUID != e.ConnectionUID &&
		ValidConfigID(e.ClusterID) && ValidOpenBaoNamespace(e.OpenBaoNamespace) &&
		e.Path != "" && e.Path == PolicyPath(strings.TrimPrefix(e.Path, "sys/policies/acl/"))
}

// ValidProgress checks the shape of one decision. Only diagnosis compares
// these fields with the selected resource, its generation and the caller's clock.
func (e PolicyEnforcement) ValidProgress() bool {
	if !e.State.ValidReason(e.Reason) || e.ThroughGeneration <= 0 ||
		e.Version < 0 || e.ActivationGeneration < 0 || e.ActivationGeneration > e.ThroughGeneration ||
		e.InitialSyncPolicy != "" && !e.InitialSyncPolicy.Valid() {
		return false
	}
	for _, at := range []Timestamp{e.EstablishedAt, e.ReviewStartedAt, e.ModifiedAt} {
		if at.Validate() != nil || at.State == ValueInvalid {
			return false
		}
	}
	if (e.ActivationGeneration > 0) != (e.EstablishedAt.Value != nil) || (e.ReviewAction != "") != (e.ReviewStartedAt.Value != nil) ||
		e.ModifiedAt.Value != nil && e.Version == 0 {
		return false
	}
	switch e.ReviewAction {
	case "":
	case PolicyCreate:
		if e.Version != 0 {
			return false
		}
	case PolicyUpdate, PolicyNone:
		if e.Version == 0 {
			return false
		}
	default:
		return false
	}
	switch e.State {
	case EnforcementEstablished:
		return e.ActivationGeneration > 0 && e.InitialSyncPolicy.Valid() && e.Version > 0 && e.ReviewAction == ""
	case EnforcementObserved:
		return e.ActivationGeneration == 0 && e.ReviewAction != ""
	case EnforcementChecking, EnforcementPending:
		return e.ActivationGeneration == 0
	case EnforcementHeld:
		return true
	}
	return false
}
