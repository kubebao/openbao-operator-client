package contracttest

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubebao/openbao-operator-client/diagnose"
	"github.com/kubebao/openbao-operator-client/evidence"
)

func TestConfigDeclaredModeAndRetention(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sample             string
		policy, connection evidence.DriftPolicy
		source             diagnose.ConfigModeSource
		mode               evidence.DriftPolicy
	}{
		{"observe", evidence.Observe, evidence.Enforce, diagnose.ModeResource, evidence.Observe},
		{"enforce", evidence.Enforce, evidence.Observe, diagnose.ModeResource, evidence.Enforce},
		{"observe", "", evidence.Observe, diagnose.ModeUnknown, ""},
		{"enforce", "", evidence.Enforce, diagnose.ModeUnknown, ""},
		{"enforce", "", "", diagnose.ModeUnknown, ""},
	} {
		in, opts := guardedConfigInput(t, tc.sample)
		p, c := &in.Policy.Observations[0], &in.Connection.Observations[0]
		p.DriftPolicy, c.DefaultDriftPolicy = tc.policy, tc.connection
		in.Confirm.Observations[0] = *p
		inspection := diagnose.InspectPolicy(*p, c, opts)
		equal(t, inspection.Mode, tc.mode)
		equal(t, inspection.ModeSource, tc.source)
		equal(t, inspection.Freshness, evidence.FreshnessFresh)
		equal(t, inspection.Generation, evidence.GenerationCurrent)
		equal(t, inspection.ReadyGeneration, evidence.GenerationCurrent)
		equal(t, diagnose.CheckPolicy(in, "handoff", opts).State == diagnose.Satisfied, tc.policy != "")
		equal(t, diagnose.AssessConfig(in, opts).State == diagnose.ConfigMatching, tc.policy != "")
		if tc.policy == "" {
			equal(t, inspection.Missing, []string{"mode_unconfirmed"})
			alone := diagnose.InspectPolicy(*p, nil, opts)
			equal(t, alone.ModeSource, diagnose.ModeUnknown)
			equal(t, alone.InheritsMode, false)
			equal(t, alone.Missing, []string{"mode_unconfirmed"})
		} else {
			equal(t, inspection.Missing, []string{})
		}
		p.DeletionPolicy = "Delete"
		in.Confirm.Observations[0] = *p
		result := diagnose.CheckPolicy(in, "handoff", opts)
		equal(t, result.State, diagnose.Incomplete)
		equal(t, result.Reason, "retention_unconfirmed")
		equal(t, diagnose.AssessConfig(in, opts).State, diagnose.ConfigBlocked)
		equal(t, len(result.Findings), 1)
		equal(t, result.Findings[0].Rule, diagnose.RuleConfigPrune)
	}
}

func TestInspectPolicyDistinguishesFailedConnectionFromInferredCause(t *testing.T) {
	t.Parallel()
	in, opts := configInput(t, "different")
	c := in.Connection.Observations[0]
	c.Ready, c.ReadyReason = evidence.ConditionFalse, "LoginFailed"
	c.LastSyncTime.Value = new(opts.ReferenceTime.Add(-time.Hour))
	c.DefaultDriftPolicy = evidence.Observe
	inspection := diagnose.InspectConnection(c, opts)
	equal(t, inspection.Freshness, evidence.FreshnessStale)
	equal(t, inspection.ModeSource, diagnose.ModeConnection)
	equal(t, inspection.Missing, []string{"connection_sync_stale"})
	equal(t, len(inspection.Findings), 1)
	equal(t, inspection.Findings[0].Rule, diagnose.RuleConfigConnection)
	data, err := json.Marshal(inspection)
	if err != nil || strings.Contains(string(data), "credential") || strings.Contains(string(data), "password") {
		t.Fatal("inferred a credential failure")
	}
	in.Connection.Observations[0] = c
	checked := diagnose.CheckPolicy(in, "handoff", opts)
	equal(t, checked.State, diagnose.Incomplete)
	equal(t, checked.Retryable, false)
	equal(t, len(checked.Findings), 2)
	p := in.Policy.Observations[0]
	p.DriftPolicy = ""
	c.Reference.Identity.UID = "replaced"
	p.Deleting = true
	got := diagnose.InspectPolicy(p, &c, opts)
	equal(t, got.ModeSource, diagnose.ModeUnknown)
	equal(t, slices.Contains(got.Missing, "connection_uid_mismatch"), true)
	equal(t, got.Findings[0].Rule, diagnose.RuleConfigDeleting)
	for _, f := range append(checked.Findings, got.Findings...) {
		if f.Validate() != nil {
			t.Fatal("invalid diagnostic reference")
		}
	}
}

func TestPolicyDependentsSelectOnlyUIDBoundPolicies(t *testing.T) {
	t.Parallel()
	in, _ := configInput(t, "different")
	connection := in.Connection.Observations[0]
	list := in.Policy
	list.Collection.Scope.Action = evidence.ReadList
	list.Collection.Scope.Name = ""
	policy := func(name string) evidence.ConfigPolicy {
		p := in.Policy.Observations[0]
		p.Reference.Identity.Name, p.Reference.Identity.UID = name, "uid-"+name
		c := *p.Comparison
		p.Comparison = &c
		return p
	}
	first, second, legacy, replaced, stale, other := policy(
		"a",
	), policy(
		"b",
	), policy(
		"old",
	), policy(
		"replaced",
	), policy(
		"stale",
	), policy(
		"other",
	)
	legacy.Comparison = nil
	replaced.Comparison.ConnectionUID = "retired"
	stale.ObservedGeneration = evidence.Integer{State: evidence.ValueUnknown}
	other.ConnectionName = "unrelated"
	list.Observations = []evidence.ConfigPolicy{second, stale, replaced, first, other, legacy}
	list.Collection.Items = len(list.Observations)
	for _, outcome := range []evidence.CollectionOutcome{
		evidence.CollectionComplete, evidence.CollectionPageLimit, evidence.CollectionDenied,
	} {
		list.Collection.Outcome = outcome
		got := diagnose.PolicyDependents(connection, list)
		equal(t, got.Confirmed, []evidence.ConfigPolicy{first, second})
		equal(t, got.Unverified, []evidence.ConfigPolicy{legacy, replaced, stale})
		equal(t, got.Complete, outcome == evidence.CollectionComplete)
		if !got.Complete {
			equal(t, got.Reason, "policies_"+string(outcome))
		}
		equal(t, list.Observations[0].Reference.Identity.Name, "b")
	}
	list.Collection.Outcome = evidence.CollectionComplete
	list.Collection.Items = 0
	list.Observations = nil
	equal(t, diagnose.PolicyDependents(connection, list).Complete, true)
	list.Collection.Outcome = evidence.CollectionDenied
	equal(t, diagnose.PolicyDependents(connection, list).Complete, false)
}

func TestPolicyDependentsRejectForeignOrAmbiguousScope(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"origin", "namespace", "selector", "all", "count", "time", "duplicate", "shared uid", "group", "wrong kind",
	} {
		t.Run(name, func(t *testing.T) {
			in, _ := configInput(t, "observe")
			list := in.Policy
			list.Collection.Scope.Action, list.Collection.Scope.Name = evidence.ReadList, ""
			connection := in.Connection.Observations[0]
			p := &list.Observations[0]
			switch name {
			case "origin":
				p.Reference.Identity.Origin = "elsewhere"
			case "namespace":
				p.Reference.Identity.Namespace = "other"
			case "selector":
				list.Collection.Scope.Selector = "app=other"
			case "all":
				list.Collection.Scope.Namespace = ""
			case "count":
				list.Collection.Items = 0
			case "time":
				p.Reference.CollectedAt.Value = new(list.Collection.Interval.StartedAt.Add(-time.Second))
			case "duplicate":
				list.Observations = append(list.Observations, *p)
				list.Collection.Items++
			case "shared uid":
				p.Reference.Identity.UID = connection.Reference.Identity.UID
			case "group":
				list.Collection.Scope.Group = "another.org"
			case "wrong kind":
				p.Reference.Identity.Kind = "OpenBaoDatabaseConnection"
			}
			got := diagnose.PolicyDependents(connection, list)
			if got.Complete || got.Reason == "" || len(got.Confirmed)+len(got.Unverified) > 0 {
				t.Fatal("unsafe dependent selection")
			}
		})
	}
}

func TestDependentRejectionsStayInScope(t *testing.T) {
	t.Parallel()
	in, _ := configInput(t, "observe")
	connection := in.Connection.Observations[0]
	list := in.Policy
	list.Collection.Scope.Name, list.Collection.Scope.Action = "", evidence.ReadList
	rejected := list.Observations[0].Reference
	rejected.Identity.Name, rejected.Identity.UID = "shared", "uid-shared"
	list.Collection.Items, list.Collection.Outcome = 2, evidence.CollectionPartial
	list.Collection.Rejections = []evidence.ConfigRejection{{Reference: rejected, Reason: evidence.UnsupportedConnectionRef}}
	got := diagnose.PolicyDependents(connection, list)
	equal(t, got.Rejections, list.Collection.Rejections)
	equal(t, got.Complete, false)
	equal(t, got.Reason, "policies_partial")
	equal(t, got.Confirmed, list.Observations)
	equal(t, len(got.Unverified), 0)
	for _, change := range []string{"complete", "count", "namespace", "same name", "same uid", "connection uid", "reason", "time"} {
		bad := list
		bad.Collection.Rejections = slices.Clone(list.Collection.Rejections)
		item := &bad.Collection.Rejections[0]
		switch change {
		case "complete":
			bad.Collection.Outcome = evidence.CollectionComplete
		case "count":
			bad.Collection.Items--
		case "namespace":
			item.Reference.Identity.Namespace = "other"
		case "same name":
			item.Reference.Identity.Name = list.Observations[0].Reference.Identity.Name
		case "same uid":
			item.Reference.Identity.UID = list.Observations[0].Reference.Identity.UID
		case "connection uid":
			item.Reference.Identity.UID = connection.Reference.Identity.UID
		case "reason":
			item.Reason = "CANARY"
		case "time":
			item.Reference.CollectedAt.Value = new(list.Collection.Interval.StartedAt.Add(-time.Second))
		}
		out := diagnose.PolicyDependents(connection, bad)
		if out.Complete || out.Reason == "" || len(out.Confirmed)+len(out.Unverified)+len(out.Rejections) != 0 {
			t.Fatalf("unsafe exclusion admitted for %s", change)
		}
	}
}
