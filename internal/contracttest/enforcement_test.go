package contracttest

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubebao/openbao-operator-client/adapter"
	"github.com/kubebao/openbao-operator-client/diagnose"
	"github.com/kubebao/openbao-operator-client/evidence"
)

// Keep config.json unchanged so the original projections can also exercise
// legacy reads. A guarded case explicitly adds synthetic status on the wire.
func guardedConfigInput(t *testing.T, sample string) (diagnose.ConfigInput, diagnose.ConfigOptions) {
	t.Helper()
	return projectDecision(t, sample, nil)
}

func projectDecision(
	t *testing.T,
	sample string,
	change func(spec, decision map[string]any),
) (diagnose.ConfigInput, diagnose.ConfigOptions) {
	t.Helper()
	in, opts := configInput(t, sample)
	p, c := in.Policy.Observations[0], in.Connection.Observations[0]
	var object map[string]any
	if err := json.Unmarshal(configDocumentsForTest(t)[sample], &object); err != nil {
		t.Fatal(err)
	}
	spec := object["spec"].(map[string]any)
	status := object["status"].(map[string]any)
	d := map[string]any{
		"policyUID": p.Reference.Identity.UID, "inputDigest": strings.Repeat("a", 64), "throughGeneration": *p.Generation.Value,
		"connectionUID": c.Reference.Identity.UID, "connectionKind": "OpenBaoConnection", "connectionName": p.ConnectionName,
		"connectionNamespace": p.Reference.Identity.Namespace, "connectionGeneration": *c.Generation.Value,
		"clusterID": c.ClusterID, "path": evidence.PolicyPath(p.PolicyName), "openBaoNamespace": p.OpenBaoNamespace, "version": 4,
	}
	if p.DriftPolicy == evidence.Enforce {
		d["state"], d["reason"] = "Established", "Verified"
		spec["initialSyncPolicy"], d["initialSyncPolicy"] = "RequireMatch", "RequireMatch"
		d["activationGeneration"], d["establishedAt"] = 2, "2026-12-19T22:37:58Z"
	} else {
		d["state"], d["reason"] = "Observed", "Compared"
		d["reviewStartedAt"], d["reviewAction"] = "2026-12-19T22:37:58Z", "None"
		if p.Comparison != nil {
			d["reviewAction"] = p.Comparison.Action
			if p.Comparison.Action == evidence.PolicyCreate {
				delete(d, "version")
			}
		}
	}
	if change != nil {
		change(spec, d)
	}
	status["enforcement"] = d
	raw, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	proj := adapter.ProjectionOptions{
		Origin:      "fixture",
		Contract:    adapter.ConfigV1Alpha1,
		CollectedAt: opts.ReferenceTime,
		Limits:      adapter.DefaultProjectionLimits(),
	}
	for _, read := range []*diagnose.ResourceInput[evidence.ConfigPolicy]{&in.Policy, &in.Confirm} {
		projected, err := adapter.ProjectConfigPolicy(raw, proj)
		if err != nil {
			t.Fatal(err)
		}
		read.Observations[0] = projected
	}
	return in, opts
}

func TestGuardedChecksSeparateObservationFromEstablishment(t *testing.T) {
	t.Parallel()
	for _, sample := range []string{"observe", "enforce", "different", "missing"} {
		t.Run(sample, func(t *testing.T) {
			in, opts := guardedConfigInput(t, sample)
			want := sample == "enforce"
			adoption := diagnose.AssessConfig(in, opts)
			match := diagnose.CheckPolicy(in, "handoff", opts)
			established := diagnose.CheckPolicyEstablished(in, "handoff", opts)
			equal(t, established.Requirement, diagnose.RequireEstablished)
			equal(t, adoption.Established, want)
			equal(t, match.Established, want)
			equal(t, established.Established, want)
			equal(t, established.State == diagnose.Satisfied, want)
			equal(t, established.Retryable, false)
			if !want {
				equal(t, established.Reason, "enforcement_not_requested")
			}
			legacy, _ := configInput(t, sample)
			got := diagnose.CheckPolicy(legacy, "handoff", opts)
			equal(t, got.State, diagnose.Incomplete)
			equal(t, got.Retryable, false)
			equal(t, diagnose.AssessConfig(legacy, opts).Established, false)
			equal(t, diagnose.CheckPolicyEstablished(legacy, "handoff", opts).Established, false)
			if sample == "different" || sample == "missing" {
				equal(t, got.Findings[0].Rule, diagnose.RuleConfigDrift)
			}
			if sample == "enforce" {
				equal(t, slices.Contains(got.Missing, "initial_sync_policy_missing"), true)
			}
		})
	}
}

func TestGuardedReviewDeadline(t *testing.T) {
	t.Parallel()
	in, opts := projectDecision(t, "enforce", func(_, d map[string]any) {
		delete(d, "activationGeneration")
		delete(d, "establishedAt")
		d["state"], d["reason"] = "Pending", "ReadPending"
		d["throughGeneration"], d["reviewAction"] = 1, "None"
		d["reviewStartedAt"] = "2026-12-19T22:37:58Z"
	})
	opts.MaxAge = time.Hour
	opts.ReferenceTime = opts.ReferenceTime.Add(30*time.Minute - 7*time.Second)
	got := diagnose.CheckPolicyEstablished(in, "handoff", opts)
	equal(t, got.Reason, "enforcement_pending")
	equal(t, got.Retryable, true)
	opts.ReferenceTime = opts.ReferenceTime.Add(time.Nanosecond)
	got = diagnose.CheckPolicyEstablished(in, "handoff", opts)
	equal(t, got.Reason, "enforcement_review_expired")
	equal(t, got.Retryable, false)
}

func TestGuardedWireRejectionsKeepDiagnostics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		value any
		issue evidence.EnforcementIssue
	}{
		{"inputDigest", strings.Repeat("a", 63), evidence.EnforcementInvalid},
		{"inputDigest", strings.Repeat("A", 64), evidence.EnforcementInvalid},
		{"inputDigest", strings.Repeat("g", 64), evidence.EnforcementInvalid},
		{"state", "CANARY", evidence.EnforcementUnsupported},
		{"reason", "Compared", evidence.EnforcementUnsupported},
		{"future", "CANARY", evidence.EnforcementUnsupported},
		{"version", 0, evidence.EnforcementInvalid},
		{"version", nil, evidence.EnforcementInvalid},
		{"activationGeneration", 3, evidence.EnforcementInvalid},
		{"establishedAt", "2026-12-19T22:37:58.1Z", evidence.EnforcementInvalid},
		{"modifiedAt", "CANARY", evidence.EnforcementInvalid},
		{"throughGeneration", 1.5, evidence.EnforcementInvalid},
		{"initialSyncPolicy", "CANARY", evidence.EnforcementUnsupported},
		{"reviewStartedAt", "2026-12-19T22:37:58Z", evidence.EnforcementInvalid},
		{"reviewAction", "Update", evidence.EnforcementInvalid},
		{"connectionName", "../CANARY", evidence.EnforcementInvalid},
		{"connectionUID", nil, evidence.EnforcementInvalid},
		{"path", "sys/policies/acl/../CANARY", evidence.EnforcementInvalid},
	} {
		t.Run(tc.field, func(t *testing.T) {
			in, opts := projectDecision(t, "enforce", func(_, d map[string]any) { d[tc.field] = tc.value })
			p := in.Policy.Observations[0]
			equal(t, p.EnforcementIssue, tc.issue)
			equal(t, p.Enforcement == nil, true)
			equal(t, p.Comparison.Action, evidence.PolicyNone)
			assertGuardGap(t, in, opts, string(tc.issue))
			assertSanitizedDecision(t, in, opts)
		})
	}
	for _, field := range []string{
		"state", "reason", "policyUID", "inputDigest", "connectionKind", "connectionNamespace",
		"connectionName", "connectionUID", "connectionGeneration", "clusterID", "openBaoNamespace", "path", "initialSyncPolicy",
		"activationGeneration", "establishedAt", "throughGeneration", "version",
	} {
		t.Run("missing "+field, func(t *testing.T) {
			in, opts := projectDecision(t, "enforce", func(_, d map[string]any) { delete(d, field) })
			assertGuardGap(t, in, opts, "enforcement_invalid")
		})
	}
	in, opts := projectDecision(t, "enforce", func(spec, _ map[string]any) { spec["initialSyncPolicy"] = "CANARY" })
	assertGuardGap(t, in, opts, "enforcement_unsupported")
	assertSanitizedDecision(t, in, opts)
	in, opts = projectDecision(t, "enforce", func(spec, _ map[string]any) { delete(spec, "initialSyncPolicy") })
	assertGuardGap(t, in, opts, "initial_sync_policy_missing")
}

func assertSanitizedDecision(t *testing.T, in diagnose.ConfigInput, opts diagnose.ConfigOptions) {
	t.Helper()
	data, err := json.Marshal([]any{
		in, diagnose.CheckPolicy(in, "handoff", opts),
		diagnose.CheckPolicyEstablished(in, "handoff", opts), diagnose.InspectPolicy(in.Policy.Observations[0], nil, opts),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"CANARY", "inputDigest", strings.Repeat("a", 64), "HTTP 403", "hcl"} {
		if strings.Contains(string(data), marker) {
			t.Fatal("unsafe decision content reached evidence or diagnostics")
		}
	}
}

func assertGuardGap(t *testing.T, in diagnose.ConfigInput, opts diagnose.ConfigOptions, reason string) {
	t.Helper()
	for _, check := range []func(diagnose.ConfigInput, string, diagnose.ConfigOptions) diagnose.RequirementResult{
		diagnose.CheckPolicy, diagnose.CheckPolicyEstablished,
	} {
		got := check(in, "handoff", opts)
		equal(t, got.State, diagnose.Incomplete)
		equal(t, got.Retryable, false)
		equal(t, got.Established, false)
		equal(t, got.Reason, reason)
	}
	got := diagnose.AssessConfig(in, opts)
	equal(t, got.State, diagnose.ConfigUnknown)
	equal(t, got.Established, false)
	equal(t, got.Reason, reason)
}

func TestGuardedBindingsAndContinuity(t *testing.T) {
	t.Parallel()
	for k, v := range map[string]any{
		"policyUID": "replacement", "connectionName": "other", "connectionNamespace": "other",
		"connectionUID": "previous", "connectionGeneration": 2, "clusterID": "other", "openBaoNamespace": "other",
		"path": "sys/policies/acl/other", "initialSyncPolicy": "Reconcile",
	} {
		t.Run(k, func(t *testing.T) {
			in, opts := projectDecision(t, "enforce", func(_, d map[string]any) { d[k] = v })
			assertGuardGap(t, in, opts, "enforcement_binding_mismatch")
		})
	}
	in, opts := projectDecision(t, "enforce", func(_, d map[string]any) {
		d["connectionKind"], d["connectionNamespace"] = "ClusterOpenBaoConnection", ""
	})
	assertGuardGap(t, in, opts, "enforcement_binding_mismatch")
	in, opts = guardedConfigInput(t, "enforce")
	assertSanitizedDecision(t, in, opts)
	for _, read := range []*diagnose.ResourceInput[evidence.ConfigPolicy]{&in.Policy, &in.Confirm} {
		p := &read.Observations[0]
		p.Generation.Value = new(int64(7))
		p.ReadyGeneration, p.ObservedGeneration = p.Generation, p.Generation
		p.Enforcement.ThroughGeneration = 7
	}
	equal(t, diagnose.CheckPolicyEstablished(in, "handoff", opts).Established, true)
	d := in.Confirm.Observations[0].Enforcement
	d.ThroughGeneration = 6
	assertGuardGap(t, in, opts, "enforcement_generation_unconfirmed")
	d.ThroughGeneration = 7
	d.ActivationGeneration = 3
	assertGuardGap(t, in, opts, "enforcement_changed")
	d.ActivationGeneration = 2
	d.Version++
	assertGuardGap(t, in, opts, "enforcement_changed")
	d.Version--
	d.EstablishedAt.Value = new(d.EstablishedAt.Value.Add(-time.Minute))
	assertGuardGap(t, in, opts, "enforcement_changed")
	d.EstablishedAt.Value = new(opts.ReferenceTime.Add(time.Second))
	assertGuardGap(t, in, opts, "enforcement_time_inconsistent")

	in, opts = guardedConfigInput(t, "observe")
	in.Confirm.Observations[0].LastSyncTime.Value = new(opts.ReferenceTime.Add(-time.Hour))
	got := diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, got.Reason, "policy_sync_stale")
	equal(t, slices.Contains(got.Missing, "enforcement_time_inconsistent"), true)
	equal(t, got.Retryable, false)
}

func TestGuardedHoldRetainsComparisonAndFailure(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{
		"ReviewRequired", "ReviewExpired", "InputChanged", "BindingChanged", "GenerationGap", "Interrupted",
		"TargetOccupied", "TargetMissing", "TargetExpiring", "RevisionChanged", "ActionChanged",
		"UnsupportedResponse", "WriteFailed", "VerificationFailed",
	} {
		t.Run(reason, func(t *testing.T) {
			in, opts := projectDecision(t, "enforce", func(_, d map[string]any) {
				d["state"], d["reason"] = "Held", reason
				d["connectionUID"], d["initialSyncPolicy"] = "old-binding", "Reconcile"
			})
			p := &in.Confirm.Observations[0]
			p.Ready, p.ReadyReason = evidence.ConditionFalse, "EnforcementHeld"
			p.Stalled, p.StalledGeneration = evidence.ConditionTrue, p.Generation
			p.Problem = &evidence.ConfigProblem{Source: "OpenBao", Stage: "Verify", Code: "Forbidden"}
			for _, action := range []evidence.PolicyAction{evidence.PolicyNone, evidence.PolicyCreate, evidence.PolicyUpdate} {
				p.Comparison.Action = action
				if action == evidence.PolicyUpdate {
					p.Comparison.DifferingFields = []string{"policy"}
				}
				for _, check := range []func(diagnose.ConfigInput, string, diagnose.ConfigOptions) diagnose.RequirementResult{
					diagnose.CheckPolicy, diagnose.CheckPolicyEstablished,
				} {
					got := check(in, "handoff", opts)
					equal(t, got.State, diagnose.Blocked)
					equal(t, got.Reason, "enforcement_held")
					equal(t, got.Retryable, false)
					equal(t, got.Established, false)
					equal(t, slices.Contains(got.Missing, "comparison_inconsistent"), false)
					equal(t, hasRule(got, diagnose.RuleConfigHold), true)
					equal(t, hasRule(got, diagnose.RuleConfigPolicy), true)
					equal(t, hasRule(got, diagnose.RuleConfigDrift), action != evidence.PolicyNone)
					if _, err := diagnose.CanonicalFindings(got.Findings); err != nil {
						t.Fatal(err)
					}
				}
				equal(t, diagnose.AssessConfig(in, opts).State, diagnose.ConfigBlocked)
			}
			p.LastSyncTime = evidence.Timestamp{State: evidence.ValueUnknown}
			p.Comparison = nil
			got := diagnose.CheckPolicy(in, "handoff", opts)
			equal(t, got.Reason, "enforcement_held")
			equal(t, slices.Contains(got.Missing, "comparison_missing"), true)
			equal(t, slices.Contains(got.Missing, "policy_sync_unknown"), true)
			in.Policy.Observations[0] = *p
			in.Confirm.Collection.Outcome = evidence.CollectionDenied
			in.Confirm.Collection.Items = 0
			in.Confirm.Observations = nil
			got = diagnose.CheckPolicy(in, "handoff", opts)
			equal(t, got.Reason, "confirmation_denied")
			equal(t, got.Retryable, false)
			equal(t, hasRule(got, diagnose.RuleConfigHold), true)
			equal(t, hasRule(got, diagnose.RuleConfigPolicy), true)
		})
	}
}

func hasRule(got diagnose.RequirementResult, rule diagnose.RuleID) bool {
	return slices.ContainsFunc(got.Findings, func(f diagnose.Finding) bool { return f.Rule == rule })
}

func TestGuardedProgressRetainsPinsAndTimeout(t *testing.T) {
	t.Parallel()
	for state, reason := range map[string]string{"Checking": "Activating", "Pending": "ReadPending"} {
		t.Run(state, func(t *testing.T) {
			in, opts := projectDecision(t, "enforce", func(_, d map[string]any) {
				delete(d, "activationGeneration")
				delete(d, "establishedAt")
				d["state"], d["reason"] = state, reason
				d["throughGeneration"], d["reviewAction"] = 1, "None"
				d["reviewStartedAt"] = "2026-12-19T22:37:58Z"
			})
			p := &in.Policy.Observations[0]
			p.Comparison = nil
			p.LastSyncTime = evidence.Timestamp{State: evidence.ValueUnknown}
			p.Ready, p.ReadyReason = evidence.ConditionUnknown, "Reconciling"
			if state == "Pending" {
				p.Ready, p.ReadyReason = evidence.ConditionFalse, "InitialComparisonFailed"
				p.Problem = &evidence.ConfigProblem{Source: "OpenBao", Stage: "Compare", Code: "Timeout"}
			}
			in.Confirm.Observations[0] = *p
			got := diagnose.CheckPolicyEstablished(in, "handoff", opts)
			equal(t, got.State, diagnose.Incomplete)
			equal(t, got.Reason, "enforcement_"+strings.ToLower(state))
			equal(t, got.Retryable, true)
			equal(t, got.Established, false)
			equal(t, hasRule(got, diagnose.RuleConfigPolicy), state == "Pending")
			equal(t, diagnose.AssessConfig(in, opts).Reason, got.Reason)
			in.Connection.Observations[0].Reference.Identity.UID = "replaced"
			got = diagnose.CheckPolicy(in, "handoff", opts)
			equal(t, got.Retryable, false)
			equal(t, slices.Contains(got.Missing, "enforcement_binding_mismatch"), true)
			in.Connection.Observations[0].Reference.Identity.UID = p.Enforcement.ConnectionUID
			if state == "Pending" {
				p.Problem.Code = "RequestFailed"
				got = diagnose.CheckPolicy(in, "handoff", opts)
				equal(t, got.Reason, "enforcement_pending")
				equal(t, got.Retryable, true)
				equal(t, hasRule(got, diagnose.RuleConfigPolicy), true)
				for _, stage := range []evidence.ConfigProblemStage{"Write", "Verify"} {
					p.Problem.Stage = stage
					got = diagnose.CheckPolicy(in, "handoff", opts)
					equal(t, got.Reason, "policy_not_ready")
					equal(t, got.Retryable, false)
				}
			}
			for _, code := range []evidence.ConfigProblemCode{"Forbidden", "Conflict", "InvalidResponse"} {
				p.Problem = &evidence.ConfigProblem{Source: "OpenBao", Stage: "Compare", Code: code}
				got = diagnose.CheckPolicy(in, "handoff", opts)
				equal(t, got.Reason, "policy_not_ready")
				equal(t, got.Retryable, false)
			}
		})
	}
}

func TestGuardedEditsAndMixedReads(t *testing.T) {
	t.Parallel()
	in, opts := guardedConfigInput(t, "enforce")
	p := &in.Confirm.Observations[0]
	p.Enforcement = nil
	assertGuardGap(t, in, opts, "enforcement_missing")
	p.Enforcement = in.Policy.Observations[0].Enforcement
	in.Policy.Observations[0].Enforcement = nil
	assertGuardGap(t, in, opts, "enforcement_missing")

	in, opts = projectDecision(t, "enforce", func(_, d map[string]any) {
		delete(d, "activationGeneration")
		delete(d, "establishedAt")
		d["state"], d["reason"] = "Pending", "ReadPending"
		d["throughGeneration"], d["reviewAction"] = 1, "None"
		d["reviewStartedAt"] = "2026-12-19T22:37:58Z"
	})
	d := in.Confirm.Observations[0].Enforcement
	d.State, d.Reason = evidence.EnforcementChecking, "Activating"
	got := diagnose.CheckPolicyEstablished(in, "handoff", opts)
	equal(t, got.State, diagnose.Incomplete)
	equal(t, got.Retryable, true)
	d.ReviewStartedAt.Value = new(d.ReviewStartedAt.Value.Add(time.Second))
	assertGuardGap(t, in, opts, "enforcement_changed")
	d.ReviewStartedAt = in.Policy.Observations[0].Enforcement.ReviewStartedAt
	d.Version++
	assertGuardGap(t, in, opts, "enforcement_changed")
	in, opts = guardedConfigInput(t, "observe")
	in.Confirm.Observations[0].Comparison = nil
	equal(t, diagnose.CheckPolicyEstablished(in, "handoff", opts).Retryable, false)

	in, opts = projectDecision(t, "enforce", func(_, d map[string]any) {
		d["modifiedAt"] = "2026-12-19T22:37:55.999999999Z"
	})
	equal(t, diagnose.CheckPolicyEstablished(in, "handoff", opts).Established, true)
	in.Confirm.Observations[0].Enforcement.ModifiedAt = evidence.Timestamp{State: evidence.ValueUnknown}
	assertGuardGap(t, in, opts, "enforcement_changed")
	in, opts = projectDecision(t, "enforce", func(_, d map[string]any) {
		d["modifiedAt"] = "2026-12-19T22:38:06Z"
	})
	assertGuardGap(t, in, opts, "enforcement_time_inconsistent")
}

func TestGuardedPartialStatusRetainsKnownFailure(t *testing.T) {
	t.Parallel()
	in, opts := projectDecision(t, "enforce", func(_, d map[string]any) {
		d["state"], d["reason"] = "Held", "VerificationFailed"
		d["future"] = "CANARY"
	})
	p := &in.Policy.Observations[0]
	p.Problem = &evidence.ConfigProblem{Source: "OpenBao", Stage: "Verify", Code: "Forbidden"}
	in.Confirm.Observations[0] = *p
	got := diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, got.Reason, "policy_not_ready")
	equal(t, got.Retryable, false)
	equal(t, got.Established, false)
	equal(t, hasRule(got, diagnose.RuleConfigHold), true)
	equal(t, hasRule(got, diagnose.RuleConfigPolicy), true)
	equal(t, slices.Contains(got.Missing, "enforcement_unsupported"), true)
	equal(t, p.Enforcement.Reason, evidence.EnforcementReason("VerificationFailed"))
	equal(t, p.Comparison.Action, evidence.PolicyNone)
	assertSanitizedDecision(t, in, opts)
}

func TestGuardedDependentBinding(t *testing.T) {
	t.Parallel()
	in, _ := guardedConfigInput(t, "enforce")
	list := in.Policy
	list.Collection.Scope.Name, list.Collection.Scope.Action = "", evidence.ReadList
	c := in.Connection.Observations[0]
	p := &list.Observations[0]
	equal(t, len(diagnose.PolicyDependents(c, list).Confirmed), 1)
	p.Enforcement.ConnectionUID = "retired"
	got := diagnose.PolicyDependents(c, list)
	equal(t, len(got.Confirmed), 0)
	equal(t, len(got.Unverified), 1)
	p.Enforcement.State, p.Enforcement.Reason = evidence.EnforcementHeld, "BindingChanged"
	equal(t, len(diagnose.PolicyDependents(c, list).Confirmed), 1)
	p.Comparison = nil
	equal(t, len(diagnose.PolicyDependents(c, list).Confirmed), 0)
}

func TestGuardedFirstGenerationRequiresAbsent(t *testing.T) {
	t.Parallel()
	for _, choice := range []string{"RequireAbsent", "RequireMatch", "Reconcile"} {
		in, opts := projectDecision(t, "enforce", func(spec, d map[string]any) {
			spec["initialSyncPolicy"], d["initialSyncPolicy"] = choice, choice
			d["activationGeneration"], d["throughGeneration"] = 1, 1
		})
		for _, p := range []*evidence.ConfigPolicy{&in.Policy.Observations[0], &in.Confirm.Observations[0]} {
			p.Generation.Value = new(int64(1))
			p.ReadyGeneration, p.ObservedGeneration = p.Generation, p.Generation
		}
		if choice == "RequireAbsent" {
			equal(t, diagnose.CheckPolicyEstablished(in, "handoff", opts).Established, true)
		} else {
			assertGuardGap(t, in, opts, "enforcement_invalid")
		}
	}
}
