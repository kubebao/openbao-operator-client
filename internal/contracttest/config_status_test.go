package contracttest

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubebao/openbao-operator-client/adapter"
	"github.com/kubebao/openbao-operator-client/diagnose"
	"github.com/kubebao/openbao-operator-client/evidence"
)

const receipt = `"lastWrite":{"acknowledgedAt":"2026-12-19T22:37:57Z","generation":1,"action":"Update",
	"connectionUID":"previous","connectionGeneration":2,"clusterID":"earlier","openBaoNamespace":"team",
	"path":"sys/policies/acl/app-read"}`

func statusSibling(t *testing.T, sample, fields string) ([]byte, adapter.ProjectionOptions) {
	t.Helper()
	raw := strings.Replace(string(configDocumentsForTest(t)[sample]), `"status": {`, `"status": {`+fields+",", 1)
	return []byte(raw), adapter.ProjectionOptions{
		Origin: "fixture", CollectedAt: time.Date(2026, 12, 19, 22, 38, 5, 0, time.UTC),
		Contract: adapter.ConfigV1Alpha1, Limits: adapter.DefaultProjectionLimits(),
	}
}

func TestPolicyWriteIsHistorical(t *testing.T) {
	t.Parallel()
	in, opts := guardedConfigInput(t, "enforce")
	raw, projection := statusSibling(t, "enforce", receipt+`,"readStartedAt":"2026-12-19T22:37:58Z","futureField":"CANARY"`)
	p, err := adapter.ProjectConfigPolicy(raw, projection)
	if err != nil || p.LastWrite == nil || p.LastWrite.ConnectionUID != "previous" || p.LastWrite.Generation != 1 ||
		p.LastWrite.Action != evidence.PolicyUpdate || p.ReadStartedAt.Value == nil || p.Comparison.ConnectionUID == "previous" {
		t.Fatal("lost original receipt or current binding")
	}
	p.InitialSyncPolicy, p.Enforcement = in.Policy.Observations[0].InitialSyncPolicy, in.Policy.Observations[0].Enforcement
	in.Confirm.Observations[0] = p
	change := diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, change.State, diagnose.Incomplete)
	equal(t, change.Reason, "comparison_changed")
	equal(t, change.Retryable, true)
	in.Policy.Observations[0] = p
	equal(t, diagnose.CheckPolicy(in, "handoff", opts).State, diagnose.Satisfied)
	data, err := json.Marshal(p)
	if err != nil || strings.Contains(string(data), "CANARY") {
		t.Fatal("unexpected sibling retained")
	}
	p.LastWrite.AcknowledgedAt = opts.ReferenceTime.Add(-6 * time.Second)
	got := diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, got.Reason, "policy_sync_inconsistent")
	equal(t, got.Retryable, false)
	p.LastWrite.AcknowledgedAt = opts.ReferenceTime.Add(time.Second)
	equal(t, diagnose.CheckPolicy(in, "handoff", opts).State, diagnose.Incomplete)
}

func TestMalformedPolicySiblings(t *testing.T) {
	t.Parallel()
	for _, fields := range []string{
		`"problem":null`, `"problem":{"source":"OpenBao","stage":"Verify"}`,
		`"problem":{"source":"OpenBao","stage":"CANARY","code":"Forbidden"}`,
		`"problem":{"source":"CANARY","stage":"Verify","code":"Forbidden"}`,
		`"problem":{"source":"OpenBao","stage":"Compare","code":"CANARY"}`,
		`"problem":{"source":"OpenBao","stage":"Verify","code":"Forbidden","message":"CANARY"}`,
		`"readStartedAt":null`, `"readStartedAt":"2026-12-19T22:38:04Z"`, `"readStartedAt":"2026-12-19T22:37:57-24:00"`,
		`"lastWrite":null`, `"lastWrite":{}`, `"lastWrite":"CANARY"`,
		strings.Replace(receipt, "Update", "None", 1), strings.Replace(receipt, "previous", "a/b", 1),
		strings.Replace(receipt, "earlier", "", 1), strings.Replace(receipt, `"team"`, `"team/"`, 1),
		strings.Replace(receipt, `"generation":1`, `"generation":3`, 1),
		strings.Replace(receipt, `"generation":1`, `"generation":1.5`, 1),
		strings.Replace(receipt, `"connectionGeneration":2`, `"connectionGeneration":0`, 1),
		strings.Replace(receipt, `"openBaoNamespace":"team",`, "", 1),
		strings.Replace(receipt, "app-read", "../x", 1), strings.Replace(receipt, "22:37:57", "25:00:00", 1),
		strings.Replace(receipt, `"action"`, `"extra":"CANARY","action"`, 1),
	} {
		raw, projection := statusSibling(t, "enforce", fields)
		if _, err := adapter.ProjectConfigPolicy(raw, projection); err == nil || strings.Contains(err.Error(), "CANARY") {
			t.Errorf("unsafe projected sibling %s", fields)
		}
	}
	raw, projection := statusSibling(t, "denied", `"readStartedAt":"2026-12-19T22:37:58Z"`)
	if _, err := adapter.ProjectConfigPolicy(raw, projection); err == nil {
		t.Fatal("start without a comparison")
	}
}

func TestOperatorProblemsRemainSeparateFromReaderDenial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ source, stage, code, reason string }{
		{"OpenBao", "Verify", "Forbidden", "VerificationFailed"},
		{"OpenBao", "Write", "Forbidden", "RequestFailed"},
		{"OpenBao", "Write", "RequestFailed", "RequestFailed"},
		{"OpenBao", "Compare", "Forbidden", "InitialComparisonFailed"},
		{"Kubernetes", "Resolve", "ConfigMapNotFound", "ReferenceNotFound"},
		{"Kubernetes", "Resolve", "Forbidden", "ConnectionFailed"},
	} {
		t.Run(tc.stage+tc.code, func(t *testing.T) {
			in, opts := configInput(t, "denied")
			fields := fmt.Sprintf(`"problem":{"source":%q,"stage":%q,"code":%q}`, tc.source, tc.stage, tc.code)
			raw, projection := statusSibling(t, "denied", fields)
			raw = []byte(strings.Replace(string(raw), `"reason": "RequestFailed"`, `"reason": "`+tc.reason+`"`, 1))
			p, err := adapter.ProjectConfigPolicy(raw, projection)
			if err != nil || p.Problem == nil || p.ReadyReason != tc.reason || p.LastWrite != nil {
				t.Fatal("missing problem or inferred receipt")
			}
			for _, sync := range []evidence.Timestamp{
				{State: evidence.ValueUnknown},
				{State: evidence.ValueReported, Value: new(opts.ReferenceTime.Add(-time.Hour))},
			} {
				p.LastSyncTime = sync
				in.Policy.Observations[0], in.Confirm.Observations[0] = p, p
				view := diagnose.InspectPolicy(p, nil, opts)
				equal(t, view.Problem, p.Problem)
				equal(t, string(view.Problem.Stage), tc.stage)
				equal(t, string(view.Problem.Source), tc.source)
				equal(t, string(view.Problem.Code), tc.code)
				result := diagnose.CheckPolicy(in, "handoff", opts)
				equal(t, result.State, diagnose.Incomplete)
				equal(t, result.Reason, "policy_not_ready")
				equal(t, result.Retryable, false)
				equal(t, len(result.Findings), 1)
				equal(t, slices.Contains(result.Missing, "comparison_missing"), true)
				equal(t, slices.Contains(result.Missing, "policy_sync_"+string(view.Freshness)), true)
				equal(t, diagnose.AssessConfig(in, opts).State, diagnose.ConfigBlocked)
				if sync.Value == nil {
					equal(t, view.ObservationAge == nil, true)
				} else {
					equal(t, *view.ObservationAge, time.Hour)
				}
				if result.Findings[0].Validate() != nil || !strings.Contains(result.Findings[0].Summary, tc.stage) {
					t.Fatal("lost current failure stage")
				}
			}
			in.Connection.Collection.Outcome = evidence.CollectionDenied
			in.Connection.Collection.Items = 0
			in.Connection.Observations = nil
			in.Confirm = diagnose.ResourceInput[evidence.ConfigPolicy]{}
			result := diagnose.CheckPolicy(in, "handoff", opts)
			equal(t, result.Reason, "connection_denied")
			equal(t, result.Retryable, false)
			equal(t, result.Findings[0].Rule, diagnose.RuleConfigPolicy)
			equal(t, slices.Contains(result.Missing, "comparison_missing"), true)
		})
	}
}

func TestConfigFailureAndIdentityPrecedence(t *testing.T) {
	t.Parallel()
	in, opts := configInput(t, "observe")
	p := &in.Confirm.Observations[0]
	p.Problem = &evidence.ConfigProblem{Source: "OpenBao", Stage: "Verify", Code: "Forbidden"}
	equal(t, diagnose.CheckPolicy(in, "handoff", opts).Reason, "policy_not_ready")
	p.Stalled, p.StalledGeneration = evidence.ConditionTrue, p.Generation
	p.Problem = nil
	equal(t, diagnose.CheckPolicy(in, "handoff", opts).Reason, "policy_not_ready")
	p.Paused = true
	equal(t, diagnose.CheckPolicy(in, "handoff", opts).Reason, "paused")
	in.Connection.Observations[0].Reference.Identity.UID = "replaced"
	got := diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, got.Reason, "connection_uid_mismatch")
	equal(t, got.Retryable, false)
	equal(t, len(got.Findings), 2)
	in, opts = guardedConfigInput(t, "denied")
	for _, p := range []*evidence.ConfigPolicy{&in.Policy.Observations[0], &in.Confirm.Observations[0]} {
		p.ReadyGeneration = evidence.Integer{State: evidence.ValueReported, Value: new(int64(1))}
		p.Problem = &evidence.ConfigProblem{Source: "OpenBao", Stage: "Write", Code: "Forbidden"}
		equal(t, diagnose.InspectPolicy(*p, nil, opts).Problem == nil, true)
	}
	got = diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, got.Reason, "policy_generation_unconfirmed")
	equal(t, len(got.Findings), 0)
	equal(t, got.Retryable, true)
}

func TestConfigLoginAndClockEvidence(t *testing.T) {
	t.Parallel()
	raw, projection := statusSibling(t, "connection", `"problem":{"source":"OpenBao","stage":"Login","code":"Forbidden"}`)
	c, err := adapter.ProjectConfigConnection(raw, projection)
	if err != nil {
		t.Fatal(err)
	}
	in, opts := configInput(t, "observe")
	c.Ready, c.ReadyReason = evidence.ConditionFalse, "LoginFailed"
	c.LastSyncTime = evidence.Timestamp{State: evidence.ValueUnknown}
	in.Connection.Observations[0] = c
	view := diagnose.InspectConnection(c, opts)
	equal(t, string(view.Problem.Stage), "Login")
	equal(t, view.ObservationAge == nil, true)
	got := diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, got.Reason, "connection_not_ready")
	equal(t, got.Retryable, false)
	equal(t, slices.Contains(got.Missing, "connection_sync_unknown"), true)
	in, opts = configInput(t, "observe")
	p := in.Policy.Observations[0]
	equal(t, *diagnose.InspectPolicy(p, nil, opts).ObservationAge, 6*time.Second)
	p.LastSyncTime.Value = new(opts.ReferenceTime.Add(time.Nanosecond))
	policy := diagnose.InspectPolicy(p, nil, opts)
	equal(t, policy.Freshness, evidence.FreshnessInconsistent)
	equal(t, policy.ObservationAge == nil, true)
}

func TestPolicyProgressAndPostWriteDrift(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"Reconciling", "Applying", "VerificationPending"} {
		in, opts := guardedConfigInput(t, "postwrite")
		p := in.Policy.Observations[0]
		p.Ready, p.ReadyReason = evidence.ConditionUnknown, reason
		in.Policy.Observations[0], in.Confirm.Observations[0] = p, p
		got := diagnose.CheckPolicy(in, "handoff", opts)
		equal(t, got.State, diagnose.Incomplete)
		equal(t, got.Reason, "comparison_missing")
		equal(t, got.Retryable, true)
		equal(t, len(got.Findings), 0)
	}
	for _, action := range []evidence.PolicyAction{evidence.PolicyCreate, evidence.PolicyUpdate} {
		in, opts := guardedConfigInput(t, "enforce")
		p := in.Policy.Observations[0]
		p.Ready, p.ReadyReason = evidence.ConditionFalse, "DriftAfterWrite"
		p.Comparison.Action = action
		if action == evidence.PolicyUpdate {
			p.Comparison.DifferingFields = []string{"policy"}
		}
		in.Policy.Observations[0], in.Confirm.Observations[0] = p, p
		got := diagnose.CheckPolicy(in, "handoff", opts)
		equal(t, got.State, diagnose.Unmet)
		equal(t, got.Reason, "drift_after_write")
		equal(t, got.Retryable, true)
		in.Confirm.Observations[0].LastSyncTime.Value = new(opts.ReferenceTime.Add(-time.Hour))
		equal(t, diagnose.CheckPolicy(in, "handoff", opts).State, diagnose.Incomplete)
		in.Confirm.Observations[0] = p
		in.Policy.Observations[0].Comparison = nil
		got = diagnose.CheckPolicy(in, "handoff", opts)
		equal(t, got.State, diagnose.Incomplete)
		equal(t, got.Reason, "policy_not_ready")
		equal(t, got.Retryable, false)
	}
}

func TestStaleReadCannotHideTerminalWaitEvidence(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"wrong mode", "future policy", "replacement", "wrong path", "unverified", "missing field set"} {
		t.Run(name, func(t *testing.T) {
			in, opts := configInput(t, "observe")
			in.Connection.Observations[0].LastSyncTime.Value = new(opts.ReferenceTime.Add(-time.Hour))
			if name == "future policy" {
				in.Confirm.Observations[0].LastSyncTime.Value = new(opts.ReferenceTime.Add(time.Nanosecond))
			} else {
				mutateConfigEvidence(name, &in, &opts)
			}
			got := diagnose.CheckPolicy(in, "handoff", opts)
			equal(t, got.State, diagnose.Incomplete)
			equal(t, got.Retryable, false)
		})
	}
}
