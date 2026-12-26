package contracttest

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubebao/openbao-operator-client/adapter"
	"github.com/kubebao/openbao-operator-client/diagnose"
	"github.com/kubebao/openbao-operator-client/evidence"
)

func TestPolicyFailureAcrossReaderVersions(t *testing.T) {
	t.Parallel()
	in, opts := configInput(t, "denied")
	raw, projection := statusSibling(t, "denied", `"problem":{"source":"OpenBao","stage":"Verify","code":"Forbidden"}`)
	first, err := adapter.ProjectConfigPolicy(raw, projection)
	if err != nil {
		t.Fatal(err)
	}
	first.LastSyncTime = evidence.Timestamp{State: evidence.ValueUnknown}
	legacy := in.Confirm.Observations[0]
	different := legacy
	different.Problem = &evidence.ConfigProblem{Source: "Kubernetes", Stage: "Resolve", Code: "Forbidden"}
	for _, tc := range []struct {
		name      string
		before    evidence.ConfigPolicy
		after     evidence.ConfigPolicy
		latest    string
		keepFirst bool
	}{
		{"legacy confirmation", first, legacy, "failed request", true},
		{"different problem", first, different, "Kubernetes / Resolve / Forbidden", true},
		{"same problem", first, first, "OpenBao / Verify / Forbidden", false},
		{"legacy initial", legacy, first, "OpenBao / Verify / Forbidden", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in.Policy.Observations[0], in.Confirm.Observations[0] = tc.before, tc.after
			for _, check := range []func(diagnose.ConfigInput, string, diagnose.ConfigOptions) diagnose.RequirementResult{
				diagnose.CheckPolicy, diagnose.CheckPolicyEstablished,
			} {
				got := check(in, "handoff", opts)
				equal(t, got.State, diagnose.Incomplete)
				equal(t, got.Reason, "policy_not_ready")
				equal(t, got.Retryable, false)
				equal(t, got.Established, false)
				for _, gap := range []string{"comparison_missing", "policy_sync_unknown", "enforcement_missing"} {
					equal(t, slices.Contains(got.Missing, gap), true)
				}
				if _, err := diagnose.CanonicalFindings(got.Findings); err != nil {
					t.Fatal(err)
				}
				if len(got.Findings) == 0 || !strings.Contains(got.Findings[0].Summary, tc.latest) {
					t.Fatal("lost the confirmation failure")
				}
				equal(t, got.Findings[0].Subsubject, "")
				if !tc.keepFirst {
					equal(t, len(got.Findings), 1)
					continue
				}
				equal(t, len(got.Findings), 2)
				prior := got.Findings[1]
				equal(t, prior.Rule, diagnose.RuleConfigPolicy)
				equal(t, prior.Subsubject, "first-read")
				equal(t, strings.Contains(prior.Summary, "OpenBao / Verify / Forbidden"), true)
				equal(t, prior.References, diagnose.InspectPolicy(first, nil, opts).Findings[0].References)
			}
		})
	}
}

func TestPolicyWaitRequiresStableEstablishmentAcrossGaps(t *testing.T) {
	t.Parallel()
	for _, gap := range []string{"connection_sync_stale", "comparison_missing", "policy_generation_unconfirmed"} {
		t.Run(gap, func(t *testing.T) {
			in, opts := guardedConfigInput(t, "enforce")
			last := &in.Confirm.Observations[0]
			switch gap {
			case "connection_sync_stale":
				in.Connection.Observations[0].LastSyncTime.Value = new(opts.ReferenceTime.Add(-time.Hour))
			case "comparison_missing":
				last.Comparison = nil
			case "policy_generation_unconfirmed":
				last.ObservedGeneration = evidence.Integer{State: evidence.ValueUnknown}
			}
			for _, check := range []func(diagnose.ConfigInput, string, diagnose.ConfigOptions) diagnose.RequirementResult{
				diagnose.CheckPolicy, diagnose.CheckPolicyEstablished,
			} {
				equal(t, check(in, "handoff", opts).Retryable, true)
				last.Enforcement.Version++
				got := check(in, "handoff", opts)
				equal(t, got.State, diagnose.Incomplete)
				equal(t, got.Reason, gap)
				equal(t, got.Retryable, false)
				equal(t, got.Established, false)
				last.Enforcement.Version--
			}
		})
	}
}

func TestPolicyDifferenceBeforeFailedConfirmation(t *testing.T) {
	t.Parallel()
	in, opts := guardedConfigInput(t, "enforce")
	first, last := &in.Policy.Observations[0], &in.Confirm.Observations[0]
	first.Ready, first.ReadyReason = evidence.ConditionFalse, "DriftAfterWrite"
	first.Comparison.Action, first.Comparison.DifferingFields = evidence.PolicyUpdate, []string{"policy"}
	last.Reference.ResourceVersion = evidence.Text{State: evidence.ValueReported, Value: new("42")}
	last.Ready, last.ReadyReason = evidence.ConditionFalse, "VerificationFailed"
	checking, _ := projectDecision(t, "enforce", func(_, d map[string]any) {
		delete(d, "activationGeneration")
		delete(d, "establishedAt")
		d["state"], d["reason"] = "Checking", "Activating"
		d["throughGeneration"], d["reviewAction"] = 1, "None"
		d["reviewStartedAt"] = "2026-12-19T22:37:58Z"
	})
	last.Enforcement = checking.Confirm.Observations[0].Enforcement
	last.Problem = &evidence.ConfigProblem{Source: "OpenBao", Stage: "Verify", Code: "Forbidden"}
	last.LastSyncTime, last.Comparison = evidence.Timestamp{State: evidence.ValueUnknown}, nil
	for _, check := range []func(diagnose.ConfigInput, string, diagnose.ConfigOptions) diagnose.RequirementResult{
		diagnose.CheckPolicy, diagnose.CheckPolicyEstablished,
	} {
		got := check(in, "handoff", opts)
		equal(t, got.State, diagnose.Incomplete)
		equal(t, got.Reason, "policy_not_ready")
		equal(t, got.Retryable, false)
		equal(t, got.Established, false)
		for _, gap := range []string{"comparison_missing", "policy_sync_unknown", "enforcement_checking"} {
			equal(t, slices.Contains(got.Missing, gap), true)
		}
		if _, err := diagnose.CanonicalFindings(got.Findings); err != nil {
			t.Fatal(err)
		}
		equal(t, len(got.Findings), 2)
		equal(t, got.Findings[0], diagnose.InspectPolicy(*last, nil, opts).Findings[0])
		equal(t, strings.Contains(got.Findings[0].Summary, "OpenBao / Verify / Forbidden"), true)
		prior := got.Findings[1]
		equal(t, prior.Rule, diagnose.RuleConfigPolicy)
		equal(t, prior.Subsubject, "first-read")
		equal(t, strings.Contains(prior.Summary, "difference after writing"), true)
		equal(t, prior.References, diagnose.InspectPolicy(*first, nil, opts).Findings[0].References)
	}
}

func TestPolicyRepeatedAndDistinctReports(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, before, after string
		rule                diagnose.RuleID
		want                int
	}{
		{"same failure", "ConnectionFailed", "ConnectionFailed", diagnose.RuleConfigPolicy, 1},
		{"different failure", "ConnectionFailed", "RequestFailed", diagnose.RuleConfigPolicy, 2},
		{"same hold", "TargetMissing", "TargetMissing", diagnose.RuleConfigHold, 1},
		{"different hold", "TargetMissing", "TargetOccupied", diagnose.RuleConfigHold, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, opts := guardedConfigInput(t, "enforce")
			for i, p := range []*evidence.ConfigPolicy{&in.Policy.Observations[0], &in.Confirm.Observations[0]} {
				reason := []string{tc.before, tc.after}[i]
				p.Ready, p.ReadyReason = evidence.ConditionFalse, reason
				if tc.rule == diagnose.RuleConfigHold {
					p.ReadyReason = "EnforcementHeld"
					p.Enforcement.State, p.Enforcement.Reason = evidence.EnforcementHeld, evidence.EnforcementReason(reason)
				}
			}
			for _, check := range []func(diagnose.ConfigInput, string, diagnose.ConfigOptions) diagnose.RequirementResult{
				diagnose.CheckPolicy, diagnose.CheckPolicyEstablished,
			} {
				got := check(in, "handoff", opts)
				if _, err := diagnose.CanonicalFindings(got.Findings); err != nil {
					t.Fatal(err)
				}
				var keys []string
				for _, finding := range got.Findings {
					if finding.Rule == tc.rule {
						keys = append(keys, finding.Subsubject)
					}
				}
				equal(t, keys, []string{"", "first-read"}[:tc.want])
			}
		})
	}
}
