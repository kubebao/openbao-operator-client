package evidence

// ConfigRejectionReason identifies an unsupported declaration without copying the input.
type ConfigRejectionReason string

const (
	// InvalidEnforcement identifies a malformed policy decision or choice.
	InvalidEnforcement ConfigRejectionReason = "invalid_enforcement"
	// UnsupportedEnforcement identifies a decision outside the supported contract.
	UnsupportedEnforcement ConfigRejectionReason = "unsupported_enforcement"
	// UnsupportedConnectionRef identifies a cluster-scoped connection reference.
	UnsupportedConnectionRef ConfigRejectionReason = "unsupported_connection_ref"
	// UnsupportedOpenBaoNamespace identifies a namespace with a trailing slash.
	UnsupportedOpenBaoNamespace ConfigRejectionReason = "unsupported_openbao_namespace"
	// UnsupportedDriftPolicy identifies a drift mode outside the supported set.
	UnsupportedDriftPolicy ConfigRejectionReason = "unsupported_drift_policy"
)

// ConfigRejection identifies an excluded LIST candidate. It establishes no dependency.
type ConfigRejection struct {
	Reference Reference             `json:"reference"`
	Reason    ConfigRejectionReason `json:"reason"`
}

func (r ConfigRejection) validFor(read Collection) bool {
	ref, scope := r.Reference, read.Scope
	id := ref.Identity
	if scope.Action != ReadList || scope.Group != "config.kubebao.org" || scope.Version != "v1alpha1" ||
		ref.Validate() != nil || ref.APIVersion != "config.kubebao.org/v1alpha1" || ref.Field != "" ||
		id.Origin != scope.Origin || (scope.Namespace != "" && id.Namespace != scope.Namespace) ||
		!ValidConfigNamespace(id.Namespace) || !ValidConfigName(id.Name) || !ValidConfigID(id.UID) ||
		!read.Interval.Contains(*ref.CollectedAt.Value) {
		return false
	}
	switch scope.Resource {
	case "openbaopolicies":
		return id.Kind == "OpenBaoPolicy" && (r.Reason == UnsupportedConnectionRef ||
			r.Reason == UnsupportedOpenBaoNamespace || r.Reason == UnsupportedDriftPolicy ||
			r.Reason == InvalidEnforcement || r.Reason == UnsupportedEnforcement)
	case "openbaoconnections":
		return id.Kind == "OpenBaoConnection" && r.Reason == UnsupportedDriftPolicy
	default:
		return false
	}
}
