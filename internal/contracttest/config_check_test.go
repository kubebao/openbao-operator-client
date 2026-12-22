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

func TestPolicyMatchWithoutInventory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sample string
		state  diagnose.RequirementState
		reason string
		retry  bool
		rule   diagnose.RuleID
	}{
		{"observe", diagnose.Satisfied, "no_write", false, ""},
		{"enforce", diagnose.Satisfied, "no_write", false, ""},
		{"different", diagnose.Unmet, "observe_drift", true, diagnose.RuleConfigDrift},
		{"missing", diagnose.Unmet, "observe_drift", true, diagnose.RuleConfigDrift},
		{"legacy", diagnose.Incomplete, "comparison_missing", false, ""},
		{"postwrite", diagnose.Incomplete, "comparison_missing", true, ""},
		{"denied", diagnose.Incomplete, "policy_not_ready", false, diagnose.RuleConfigPolicy},
		{"paused", diagnose.Incomplete, "paused", false, diagnose.RuleConfigPaused},
	} {
		t.Run(tc.sample, func(t *testing.T) {
			in, opts := guardedConfigInput(t, tc.sample)
			if tc.sample == "legacy" {
				in, opts = configInput(t, tc.sample)
			}
			in.Inventory = evidence.ConfigInventory{}
			opts.ExpectedMode = evidence.Observe
			got := diagnose.CheckPolicy(in, "handoff", opts)
			equal(t, got.Requirement, diagnose.RequireMatch)
			equal(t, got.State, tc.state)
			equal(t, got.Reason, tc.reason)
			equal(t, got.Retryable, tc.retry)
			equal(t, len(got.Missing) > 0, tc.state == diagnose.Incomplete)
			equal(t, diagnose.CheckPolicy(in, "handoff", opts), got)
			equal(t, diagnose.AssessConfig(in, opts).Reason, "inventory_incomplete")
			if tc.rule != "" {
				equal(t, len(got.Findings), 1)
				f := got.Findings[0]
				equal(t, f.Rule, tc.rule)
				if f.Validate() != nil || f.Subject != in.Policy.Observations[0].Reference.Identity || len(f.References) == 0 {
					t.Fatal("finding lost evidence or identity")
				}
			} else {
				equal(t, len(got.Findings), 0)
			}
			data, err := json.Marshal(got)
			if err != nil || strings.Contains(string(data), "HTTP 403") || strings.Contains(string(data), "Forbidden") {
				t.Fatal("reported unsupported permission inference or provider text")
			}
		})
	}
}

func TestPolicyBindingBeforeConnectionRead(t *testing.T) {
	t.Parallel()
	in, opts := guardedConfigInput(t, "different")
	p := in.Policy.Observations[0]
	equal(t, diagnose.PolicyBinding(p, "handoff"), "")
	equal(t, diagnose.PolicyBinding(p, ""), "connection_not_selected")
	equal(t, diagnose.PolicyBinding(p, "other"), "connection_name_mismatch")
	p.ConnectionName = "../other"
	equal(t, diagnose.PolicyBinding(p, p.ConnectionName), "policy_invalid")
	p = in.Policy.Observations[0]
	p.Reference.APIVersion = "config.kubebao.org/v1beta2"
	equal(t, diagnose.PolicyBinding(p, "handoff"), "policy_invalid")
	in.Confirm = diagnose.ResourceInput[evidence.ConfigPolicy]{}
	in.Connection = diagnose.ResourceInput[evidence.ConfigConnection]{}
	for _, name := range []string{"", "other"} {
		got := diagnose.CheckPolicy(in, name, opts)
		equal(t, got.State, diagnose.Incomplete)
		equal(t, got.Reason, diagnose.PolicyBinding(in.Policy.Observations[0], name))
		equal(t, got.Retryable, false)
		equal(t, len(got.Findings), 1)
		equal(t, got.Findings[0].Rule, diagnose.RuleConfigDrift)
	}
}

func TestPolicyMatchRequiresCurrentNamedEvidence(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"missing cluster id", "wrong comparison cluster", "shared UID", "replacement", "connection generation",
		"wrong connection name", "wrong namespace", "wrong path", "wrong policy", "wrong mode", "connection condition",
		"connection status", "policy condition", "policy status", "policy replacement", "changed during read",
		"read denied", "ambiguous", "cross origin", "stale policy", "future connection", "missing sync", "paused policy",
		"paused connection", "deleting", "delete policy", "unverified", "missing field set", "inconsistent fields",
		"conflict", "not ready", "wrong reason",
	} {
		t.Run(name, func(t *testing.T) {
			in, opts := guardedConfigInput(t, "observe")
			mutateConfigEvidence(name, &in, &opts)
			got := diagnose.CheckPolicy(in, "handoff", opts)
			equal(t, got.State, diagnose.Incomplete)
			equal(t, got.Retryable, slices.Contains([]string{"policy condition", "missing sync", "stale policy"}, name))
		})
	}
	in, opts := configInput(t, "legacy")
	proj := adapter.ProjectionOptions{
		Origin:      "fixture",
		CollectedAt: opts.ReferenceTime,
		Limits:      adapter.DefaultProjectionLimits(),
		Contract:    adapter.ConfigV1Alpha1,
	}
	old, err := adapter.ProjectConfigConnection(configDocumentsForTest(t)["old-connection"], proj)
	if err != nil {
		t.Fatal(err)
	}
	in.Connection.Observations[0] = old
	got := diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, got.State, diagnose.Incomplete)
	equal(t, got.Reason, "connection_sync_unknown")
}

func TestPolicyChecksRetainReportedDriftOnReadFailure(t *testing.T) {
	t.Parallel()
	for _, outcome := range []evidence.CollectionOutcome{
		evidence.CollectionDenied, evidence.CollectionReplaced, evidence.CollectionDeleted, evidence.CollectionInvalid,
		evidence.CollectionUnsupported, evidence.CollectionTimeout, evidence.CollectionCancelled,
	} {
		in, opts := guardedConfigInput(t, "different")
		in.Confirm = diagnose.ResourceInput[evidence.ConfigPolicy]{}
		in.Connection.Collection.Outcome = outcome
		in.Connection.Collection.Items = 0
		in.Connection.Observations = nil
		got := diagnose.CheckPolicy(in, "handoff", opts)
		equal(t, got.State, diagnose.Incomplete)
		equal(t, got.Retryable, false)
		equal(t, got.Reason, "connection_"+string(outcome))
		equal(t, len(got.Findings), 1)
		equal(t, got.Findings[0].Rule, diagnose.RuleConfigDrift)
	}
}

func TestPolicyPostWriteRequiresConsistentComparisons(t *testing.T) {
	t.Parallel()
	pending, opts := guardedConfigInput(t, "postwrite")
	confirmed, _ := guardedConfigInput(t, "enforce")
	confirmed.Policy.Observations[0].LastSyncTime = pending.Policy.Observations[0].LastSyncTime
	confirmed.Confirm.Observations[0].LastSyncTime = pending.Policy.Observations[0].LastSyncTime
	for _, pair := range [][2]diagnose.ConfigInput{{pending, confirmed}, {confirmed, pending}} {
		in := pair[0]
		in.Confirm = pair[1].Confirm
		got := diagnose.CheckPolicy(in, "handoff", opts)
		equal(t, got.State, diagnose.Incomplete)
		equal(t, got.Retryable, true)
	}
	equal(t, diagnose.CheckPolicy(confirmed, "handoff", opts).State, diagnose.Satisfied)
	confirmed.Confirm.Observations[0].ObservedGeneration = evidence.Integer{State: evidence.ValueReported, Value: new(int64(1))}
	got := diagnose.CheckPolicy(confirmed, "handoff", opts)
	equal(t, got.State, diagnose.Incomplete)
	equal(t, got.Retryable, true)
	confirmed.Confirm.Observations[0].ObservedGeneration = confirmed.Confirm.Observations[0].Generation
	opts.ReferenceTime = opts.ReferenceTime.Add(31 * time.Minute)
	equal(t, diagnose.CheckPolicy(confirmed, "handoff", opts).State, diagnose.Incomplete)
}

func TestPolicyCheckKeepsEarlierReportOnIncompleteConfirmation(t *testing.T) {
	t.Parallel()
	in, opts := guardedConfigInput(t, "different")
	first := in.Policy.Observations[0]
	confirmed := &in.Confirm.Observations[0]
	confirmed.Ready, confirmed.ReadyReason, confirmed.Comparison = evidence.ConditionTrue, "Synced", nil
	result := diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, result.State, diagnose.Incomplete)
	equal(t, result.Reason, "comparison_missing")
	equal(t, result.Retryable, true)
	equal(t, len(result.Findings), 1)
	equal(t, result.Findings[0].Rule, diagnose.RuleConfigDrift)
	equal(t, result.Findings[0].References[0].CollectedAt, first.Reference.CollectedAt)

	// A status change can resolve drift while the selected revision stays fixed.
	// It takes another consistent pair of GETs to establish a match.
	comparison := *first.Comparison
	comparison.Action, comparison.DifferingFields = evidence.PolicyNone, []string{}
	confirmed.Comparison = &comparison
	confirmed.Enforcement.ReviewAction = evidence.PolicyNone
	result = diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, result.State, diagnose.Incomplete)
	equal(t, result.Reason, "comparison_changed")
	equal(t, result.Retryable, true)
	equal(t, len(result.Findings), 1)
	in.Policy.Observations[0] = *confirmed
	result = diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, result.State, diagnose.Satisfied)
	equal(t, len(result.Findings), 0)
}

func TestConfigPauseRemovalKeepsReportedConditions(t *testing.T) {
	t.Parallel()
	in, opts := guardedConfigInput(t, "paused")
	in.Confirm.Observations[0].Paused = false
	policy := diagnose.InspectPolicy(in.Confirm.Observations[0], nil, opts)
	equal(t, len(policy.Findings), 1)
	equal(t, policy.Findings[0].Rule, diagnose.RuleConfigPolicy)
	result := diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, result.State, diagnose.Incomplete)
	equal(t, result.Retryable, false)
	equal(t, len(result.Findings), 2)
	equal(t, result.Findings[1].Rule, diagnose.RuleConfigPaused)

	connection := in.Connection.Observations[0]
	connection.Ready, connection.ReadyReason = evidence.ConditionFalse, "Paused"
	inspection := diagnose.InspectConnection(connection, opts)
	equal(t, len(inspection.Findings), 1)
	equal(t, inspection.Findings[0].Rule, diagnose.RuleConfigConnection)
	connection.Paused = true
	inspection = diagnose.InspectConnection(connection, opts)
	equal(t, len(inspection.Findings), 1)
	equal(t, inspection.Findings[0].Rule, diagnose.RuleConfigPaused)
}
