package diagnose

import (
	"time"

	"github.com/kubebao/openbao-operator-client/evidence"
)

// A hold can retain the previous review or establishment. A mismatch between
// those historical pins and the current target cannot release the hold.
func reportedHold(p evidence.ConfigPolicy) bool {
	d := p.Enforcement
	return d != nil && d.State == evidence.EnforcementHeld && d.State.ValidReason(d.Reason)
}

func currentHold(p evidence.ConfigPolicy) bool {
	return reportedHold(p) && currentConfig(p.ConfigResource) && p.EnforcementIssue == "" &&
		p.Enforcement.ValidBinding() && p.Enforcement.ValidProgress() && p.Enforcement.PolicyUID == p.Reference.Identity.UID
}

// Inspect one projection without granting authority. Both samples and the
// selected connection must pass the independent selection and comparison checks.
func enforcementIssue(p evidence.ConfigPolicy, c *evidence.ConfigConnection, opts ConfigOptions) string {
	switch p.EnforcementIssue {
	case evidence.EnforcementUnsupported:
		return "enforcement_unsupported"
	case "":
	default:
		return "enforcement_invalid"
	}
	if p.DriftPolicy == evidence.Enforce && p.InitialSyncPolicy == "" {
		return "initial_sync_policy_missing"
	}
	d := p.Enforcement
	switch {
	case d == nil:
		return "enforcement_missing"
	case !d.ValidBinding() || !d.ValidProgress():
		return "enforcement_invalid"
	case d.PolicyUID != p.Reference.Identity.UID:
		return "enforcement_binding_mismatch"
	case d.State == evidence.EnforcementHeld:
		return ""
	case c != nil && !evidence.ValidConfigID(c.ClusterID):
		return "cluster_id_missing"
	case !decisionBound(p, c):
		return "enforcement_binding_mismatch"
	case p.Generation.Validate() != nil || p.Generation.Value == nil:
		return "enforcement_generation_unconfirmed"
	}
	if d.EstablishedAt.Value != nil && d.EstablishedAt.Value.After(*p.Reference.CollectedAt.Value) ||
		d.ReviewStartedAt.Value != nil && d.ReviewStartedAt.Value.After(*p.Reference.CollectedAt.Value) ||
		d.ModifiedAt.Value != nil && d.ModifiedAt.Value.After(*p.Reference.CollectedAt.Value) {
		return "enforcement_time_inconsistent"
	}
	if activating(d) {
		return activationIssue(p, opts.ReferenceTime)
	}
	if d.ThroughGeneration != *p.Generation.Value {
		return "enforcement_generation_unconfirmed"
	}
	switch p.DriftPolicy {
	case evidence.Observe:
		if d.State != evidence.EnforcementObserved || p.Comparison != nil && d.ReviewAction != p.Comparison.Action {
			return "enforcement_invalid"
		}
		if sync := p.LastSyncTime.Value; sync != nil && d.ReviewStartedAt.Value.After(*sync) {
			return "enforcement_time_inconsistent"
		}
	case evidence.Enforce:
		if sync := p.LastSyncTime.Value; d.EstablishedAt.Value != nil && sync != nil && d.EstablishedAt.Value.After(*sync) {
			return "enforcement_time_inconsistent"
		}
		if d.State != evidence.EnforcementEstablished || d.ActivationGeneration == 1 && d.InitialSyncPolicy != evidence.RequireAbsent {
			return "enforcement_invalid"
		}
	default:
		return "mode_unconfirmed"
	}
	return ""
}

func decisionBound(p evidence.ConfigPolicy, c *evidence.ConfigConnection) bool {
	d := p.Enforcement
	if d.InitialSyncPolicy != p.InitialSyncPolicy || d.ConnectionKind != "OpenBaoConnection" ||
		d.ConnectionNamespace != p.Reference.Identity.Namespace || d.ConnectionName != p.ConnectionName ||
		d.OpenBaoNamespace != p.OpenBaoNamespace || d.Path != evidence.PolicyPath(p.PolicyName) {
		return false
	}
	if comparison := p.Comparison; comparison != nil &&
		(d.ConnectionUID != comparison.ConnectionUID || d.ClusterID != comparison.ClusterID ||
			comparison.ConnectionGeneration.Value == nil || d.ConnectionGeneration != *comparison.ConnectionGeneration.Value) {
		return false
	}
	return c == nil || d.ConnectionUID == c.Reference.Identity.UID && d.ClusterID == c.ClusterID &&
		c.Generation.Value != nil && d.ConnectionGeneration == *c.Generation.Value
}

func activating(d *evidence.PolicyEnforcement) bool {
	return d != nil && (d.State == evidence.EnforcementPending || d.State == evidence.EnforcementChecking)
}

// A retry cannot select a new review or extend the original deadline.
func changedReview(a, b *evidence.PolicyEnforcement) bool {
	return activating(a) && activating(b) && (a.ReviewAction != b.ReviewAction || a.Version != b.Version ||
		!sameInstant(a.ReviewStartedAt, b.ReviewStartedAt) || !sameInstant(a.ModifiedAt, b.ModifiedAt))
}

func activationIssue(p evidence.ConfigPolicy, now time.Time) string {
	d := p.Enforcement
	if p.DriftPolicy != evidence.Enforce {
		return "enforcement_invalid"
	}
	generation := *p.Generation.Value
	if d.ReviewStartedAt.Value == nil {
		if generation != 1 || d.ThroughGeneration != 1 || d.InitialSyncPolicy != evidence.RequireAbsent || d.Version != 0 {
			return "enforcement_invalid"
		}
	} else {
		if d.ThroughGeneration != generation-1 {
			return "enforcement_generation_unconfirmed"
		}
		if d.InitialSyncPolicy == evidence.RequireAbsent && d.ReviewAction != evidence.PolicyCreate ||
			d.InitialSyncPolicy == evidence.RequireMatch && d.ReviewAction != evidence.PolicyNone ||
			d.InitialSyncPolicy == evidence.Reconcile && d.ReviewAction != evidence.PolicyUpdate {
			return "enforcement_invalid"
		}
		age := now.Sub(*d.ReviewStartedAt.Value)
		if age < 0 {
			return "enforcement_time_inconsistent"
		}
		if age > 30*time.Minute {
			return "enforcement_review_expired"
		}
	}
	if d.State == evidence.EnforcementChecking {
		return "enforcement_checking"
	}
	return "enforcement_pending"
}

// Both decisions already bind to the same selection and generation. A repeated
// observation may advance its read start without changing the reviewed revision.
func sameDecision(a, b *evidence.PolicyEnforcement) bool {
	if a.State != b.State || a.InitialSyncPolicy != b.InitialSyncPolicy || a.Version != b.Version ||
		a.ActivationGeneration != b.ActivationGeneration || !sameInstant(a.EstablishedAt, b.EstablishedAt) ||
		!sameInstant(a.ModifiedAt, b.ModifiedAt) {
		return false
	}
	return a.ReviewStartedAt.Value == nil || !b.ReviewStartedAt.Value.Before(*a.ReviewStartedAt.Value)
}

func sameInstant(a, b evidence.Timestamp) bool {
	return a.Value == b.Value || a.Value != nil && b.Value != nil && a.Value.Equal(*b.Value)
}
