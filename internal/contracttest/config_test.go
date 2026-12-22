package contracttest

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kubebao/openbao-operator-client/adapter"
	"github.com/kubebao/openbao-operator-client/diagnose"
	"github.com/kubebao/openbao-operator-client/evidence"
)

type configDocuments map[string]json.RawMessage

func configDocumentsForTest(t *testing.T) configDocuments {
	t.Helper()
	data, err := fixtureFiles.ReadFile("testdata/config.json")
	if err != nil {
		t.Fatal(err)
	}
	var docs configDocuments
	if err := json.Unmarshal(data, &docs); err != nil {
		t.Fatal(err)
	}
	return docs
}

func configInput(t *testing.T, sample string) (diagnose.ConfigInput, diagnose.ConfigOptions) {
	t.Helper()
	docs := configDocumentsForTest(t)
	now := time.Date(2026, 12, 19, 22, 38, 5, 0, time.UTC)
	options := adapter.ProjectionOptions{
		Origin: "fixture", CollectedAt: now, Contract: adapter.ConfigV1Alpha1, Limits: adapter.DefaultProjectionLimits(),
	}
	inventory, err := adapter.ProjectConfigInventory(docs["inventory"], options.Limits)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := adapter.ProjectConfigPolicy(docs[sample], options)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := adapter.ProjectConfigConnection(docs["connection"], options)
	if err != nil {
		t.Fatal(err)
	}
	read := func(name, resource string) evidence.Collection {
		return evidence.Collection{
			Scope: evidence.Scope{
				Origin: "fixture", Group: "config.kubebao.org", Version: "v1alpha1", Action: evidence.ReadGet,
				Namespace: "platform", Name: name, Resource: resource,
			},
			Outcome: evidence.CollectionComplete, Items: 1, Interval: evidence.Interval{StartedAt: now, CompletedAt: now},
		}
	}
	policyRead := read("app-read", "openbaopolicies")
	return diagnose.ConfigInput{
		Inventory: inventory,
		Policy:    diagnose.ResourceInput[evidence.ConfigPolicy]{Collection: policyRead, Observations: []evidence.ConfigPolicy{policy}},
		Connection: diagnose.ResourceInput[evidence.ConfigConnection]{
			Collection: read("handoff", "openbaoconnections"), Observations: []evidence.ConfigConnection{connection},
		},
		Confirm: diagnose.ResourceInput[evidence.ConfigPolicy]{Collection: policyRead, Observations: []evidence.ConfigPolicy{policy}},
	}, diagnose.ConfigOptions{ReferenceTime: now, MaxAge: 30 * time.Minute}
}

func TestConfigPolicyDecisions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sample string
		want   diagnose.ConfigState
	}{
		{"observe", diagnose.ConfigMatching},
		{"enforce", diagnose.ConfigMatching},
		{"different", diagnose.ConfigChanges},
		{"legacy", diagnose.ConfigUnknown},
		{"paused", diagnose.ConfigBlocked},
	} {
		input, options := guardedConfigInput(t, tc.sample)
		equal(t, diagnose.AssessConfig(input, options).State, tc.want)
	}
	input, options := guardedConfigInput(t, "different")
	policy := &input.Confirm.Observations[0]
	policy.Comparison.Action = evidence.PolicyCreate
	policy.Comparison.DifferingFields = []string{}
	policy.Enforcement.ReviewAction, policy.Enforcement.Version = evidence.PolicyCreate, 0
	input.Policy.Observations[0] = *policy
	equal(t, diagnose.AssessConfig(input, options).State, diagnose.ConfigChanges)
	input, options = guardedConfigInput(t, "enforce")
	policy = &input.Confirm.Observations[0]
	input.Connection.Observations[0].DefaultDriftPolicy = evidence.Enforce
	policy.DriftPolicy = ""
	policy.PolicyName = "APP-READ"
	policy.OpenBaoNamespace = "org/team"
	input.Inventory.OpenBaoNamespace = policy.OpenBaoNamespace
	policy.Comparison.OpenBaoNamespace = policy.OpenBaoNamespace
	policy.Comparison.EffectiveDriftPolicy = evidence.Enforce
	input.Policy.Observations[0] = *policy
	options.ExpectedMode = evidence.Enforce
	equal(t, diagnose.AssessConfig(input, options).Reason, "mode_unconfirmed")
}

func TestConfigPolicyRequiresConsistentReads(t *testing.T) {
	t.Parallel()
	for _, sample := range []string{"observe", "different"} {
		t.Run(sample, func(t *testing.T) {
			input, options := guardedConfigInput(t, sample)
			for _, tc := range []struct {
				name   string
				change func(*evidence.ConfigPolicy)
			}{
				{"legacy", func(p *evidence.ConfigPolicy) { p.Comparison = nil }},
				{"unverified", func(p *evidence.ConfigPolicy) { p.Comparison.UnverifiedFields = []string{"password"} }},
				{"wrong site", func(p *evidence.ConfigPolicy) { p.Comparison.ClusterID = "elsewhere" }},
				{"old connection", func(p *evidence.ConfigPolicy) { p.Comparison.ConnectionUID = "earlier" }},
				{"old status", func(p *evidence.ConfigPolicy) { p.ObservedGeneration = evidence.Integer{State: evidence.ValueUnknown} }},
				{"deletion policy", func(p *evidence.ConfigPolicy) { p.DeletionPolicy = "Delete" }},
				{"stale", func(p *evidence.ConfigPolicy) { p.LastSyncTime.Value = new(options.ReferenceTime.Add(-time.Hour)) }},
				{"sync regressed", func(p *evidence.ConfigPolicy) { p.LastSyncTime.Value = new(options.ReferenceTime) }},
				{"changed action", func(p *evidence.ConfigPolicy) {
					p.Ready, p.ReadyReason = evidence.ConditionFalse, "DriftDetected"
					p.Comparison.Action, p.Comparison.DifferingFields = evidence.PolicyCreate, []string{}
				}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					initial, _ := guardedConfigInput(t, sample)
					tc.change(&initial.Policy.Observations[0])
					input.Policy = initial.Policy
					got := diagnose.AssessConfig(input, options)
					if got.State == diagnose.ConfigMatching || got.State == diagnose.ConfigChanges {
						t.Errorf("conflicting policy reads yielded %+v", got)
					}
				})
			}
		})
	}
	// A resync with an unchanged decision can advance the sync time and resource version.
	input, options := guardedConfigInput(t, "observe")
	input.Confirm.Observations[0].LastSyncTime.Value = new(options.ReferenceTime)
	input.Confirm.Observations[0].Reference.ResourceVersion = evidence.Text{State: evidence.ValueReported, Value: new("42")}
	equal(t, diagnose.AssessConfig(input, options).State, diagnose.ConfigMatching)
}

func TestConfigPolicyRejectsUnconfirmedFacts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason string
	}{
		{"wrong source", "source_cluster_mismatch"},
		{"missing cluster id", "cluster_id_missing"},
		{"wrong comparison cluster", "source_cluster_mismatch"},
		{"replacement", "connection_uid_mismatch"},
		{"shared UID", "connection_uid_mismatch"},
		{"connection generation", "connection_generation_unconfirmed"},
		{"wrong connection name", "connection_name_mismatch"},
		{"wrong namespace", "target_mismatch"},
		{"wrong path", "target_mismatch"},
		{"wrong policy", "target_mismatch"},
		{"wrong mode", "mode_unconfirmed"},
		{"requested mode", "mode_mismatch"},
		{"connection condition", "connection_generation_unconfirmed"},
		{"connection status", "connection_generation_unconfirmed"},
		{"policy condition", "policy_generation_unconfirmed"},
		{"policy status", "policy_generation_unconfirmed"},
		{"policy replacement", "policy_changed"},
		{"changed during read", "policy_changed"},
		{"read denied", "connection_denied"},
		{"ambiguous", "confirmation_ambiguous"},
		{"cross origin", "scope_mismatch"},
		{"stale policy", "policy_sync_stale"},
		{"future connection", "connection_sync_inconsistent"},
		{"missing sync", "connection_sync_unknown"},
		{"future export", "inventory_time_inconsistent"},
		{"export after collection", "inventory_time_inconsistent"},
		{"paused policy", "paused"},
		{"paused connection", "paused"},
		{"deleting", "retention_unconfirmed"},
		{"delete policy", "retention_unconfirmed"},
		{"unverified", "unverified_inputs"},
		{"missing field set", "fields_missing"},
		{"inconsistent fields", "comparison_inconsistent"},
		{"not ready", "comparison_inconsistent"},
		{"conflict", "policy_conflict"},
		{"wrong reason", "comparison_inconsistent"},
		{"failed reads", "inventory_incomplete"},
		{"omissions", "inventory_incomplete"},
		{"skips", "inventory_incomplete"},
		{"duplicate mapping", "inventory_incomplete"},
		{"mismatched export", "inventory_incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, options := guardedConfigInput(t, "observe")
			mutateConfigEvidence(tc.name, &input, &options)
			got := diagnose.AssessConfig(input, options)
			if got.State == diagnose.ConfigMatching || got.State == diagnose.ConfigChanges || got.Reason != tc.reason {
				t.Fatalf("unexpected assessment %+v, want %s", got, tc.reason)
			}
			equal(t, diagnose.AssessConfig(input, options), got)
		})
	}
}

func mutateConfigEvidence(name string, input *diagnose.ConfigInput, options *diagnose.ConfigOptions) {
	p, c := &input.Confirm.Observations[0], &input.Connection.Observations[0]
	comparison := p.Comparison
	missing := evidence.Integer{State: evidence.ValueUnknown}
	other := evidence.Integer{State: evidence.ValueReported, Value: new(int64(2))}
	switch name {
	case "missing cluster id":
		c.ClusterID = ""
	case "wrong source":
		input.Inventory.SourceClusterID = "elsewhere"
	case "wrong comparison cluster":
		comparison.ClusterID = "elsewhere"
	case "shared UID":
		comparison.ConnectionUID = p.Reference.Identity.UID
		c.Reference.Identity.UID = comparison.ConnectionUID
	case "replacement":
		c.Reference.Identity.UID = "replacement"
	case "connection generation":
		comparison.ConnectionGeneration = other
	case "wrong connection name":
		p.ConnectionName = "other"
	case "wrong namespace":
		comparison.OpenBaoNamespace = "other"
	case "wrong path":
		comparison.Path = "sys/policies/acl/other"
	case "wrong policy":
		p.PolicyName = "other"
	case "wrong mode":
		comparison.EffectiveDriftPolicy = evidence.Enforce
	case "requested mode":
		options.ExpectedMode = evidence.Enforce
	case "connection condition":
		c.ReadyGeneration = other
	case "connection status":
		c.ObservedGeneration = other
	case "policy condition":
		p.ReadyGeneration = missing
	case "policy status":
		p.ObservedGeneration = other
	case "policy replacement":
		p.Reference.Identity.UID = "replacement"
	case "changed during read":
		p.Generation = other
	case "read denied":
		input.Connection.Collection.Outcome = evidence.CollectionDenied
	case "ambiguous":
		input.Confirm.Observations = append(input.Confirm.Observations, *p)
	case "cross origin":
		c.Reference.Identity.Origin = "elsewhere"
	case "stale policy":
		p.LastSyncTime.Value = new(options.ReferenceTime.Add(-time.Hour))
		p.Enforcement.ReviewStartedAt.Value = new(p.LastSyncTime.Value.Add(-time.Second))
	case "future connection":
		c.LastSyncTime.Value = new(options.ReferenceTime.Add(time.Nanosecond))
	case "missing sync":
		c.LastSyncTime = evidence.Timestamp{State: evidence.ValueUnknown}
	case "future export":
		input.Inventory.ExportedAt = options.ReferenceTime.Add(time.Second)
	case "export after collection":
		input.Inventory.ExportedAt = options.ReferenceTime.Add(time.Second)
		options.ReferenceTime = options.ReferenceTime.Add(time.Minute)
	case "paused policy":
		p.Paused = true
	case "paused connection":
		c.Paused = true
	case "deleting":
		c.Deleting = true
	case "delete policy":
		p.DeletionPolicy = "Delete"
	case "unverified":
		comparison.UnverifiedFields = []string{"password"}
	case "missing field set":
		comparison.DifferingFields = nil
	case "inconsistent fields":
		comparison.DifferingFields = []string{"policy"}
	case "conflict":
		p.Ready, p.ReadyReason, p.Comparison = evidence.ConditionFalse, "Conflict", nil
	case "not ready":
		p.Ready = evidence.ConditionFalse
	case "wrong reason":
		p.ReadyReason = "Conflict"
	case "failed reads":
		input.Inventory.FailedReads = 1
	case "omissions":
		input.Inventory.Omissions = 1
	case "skips":
		input.Inventory.Skipped = 1
	case "duplicate mapping":
		input.Inventory.Items = append(input.Inventory.Items, input.Inventory.Items[0])
	case "mismatched export":
		input.Inventory.Policy = "other"
	}
}

func TestConfigProjectionRejectsUnsafeFields(t *testing.T) {
	t.Parallel()
	docs := configDocumentsForTest(t)
	opts := adapter.ProjectionOptions{
		Origin: "test", Contract: adapter.ConfigV1Alpha1, CollectedAt: time.Now(), Limits: adapter.DefaultProjectionLimits(),
	}
	for _, tc := range []struct{ from, to string }{
		{`"unverifiedFields": []`, `"unverifiedFields": null`},
		{`"differingFields": []`, `"differingFields": ["CANARY"]`},
		{`"openBaoNamespace": ""`, `"unrelated": ""`},
		{`"openBaoNamespace": ""`, `"openBaoNamespace": "a/../b"`},
		{`"action": "None"`, `"action": "Future"`},
		{`"lastSyncTime": "2026-12-19T22:37:59Z"`, `"lastSyncTime": "2026-12-18T22:37:59-24:00"`},
		{`"action": "None"`, `"action": "None","action": "Update"`},
		{`"action": "None"`, `"action": "None","unverified": true`},
		{`"name": "handoff"`, `"name": "handoff","namespace": "other"`},
		{`"OpenBaoConnection"`, `"ClusterOpenBaoConnection"`},
		{`"sys/policies/acl/app-read"`, `"sys/policies/acl/../app-read"`},
	} {
		raw := strings.Replace(string(docs["observe"]), tc.from, tc.to, 1)
		if _, err := adapter.ProjectConfigPolicy([]byte(raw), opts); err == nil || strings.Contains(err.Error(), "CANARY") {
			t.Errorf("unsafe projection of %s", tc.from)
		}
	}
	// A pending write-only input can coexist with Ready=True. Never project it as a policy.
	if _, err := adapter.ProjectConfigPolicy(docs["pending-password"], opts); err == nil {
		t.Fatal("accepted a database with an unverified password as a policy")
	}
}

func TestConfigInventoryBoundsAndSelection(t *testing.T) {
	t.Parallel()
	docs := configDocumentsForTest(t)
	limits := adapter.DefaultProjectionLimits()
	for _, tc := range []struct{ from, to string }{
		{`"skipped": []`, `"skipped": null`},
		{`"omissions": []`, `"omissions": true`},
		{`"failedReads": []`, `"unknown": []`},
		{`"complete": true`, `"complete": false, "complete": true`},
		{`"exportedAt": "2026-12-19T22:37:59Z"`, `"exportedAt": "CANARY"`},
		{`"exportedAt": "2026-12-19T22:37:59Z"`, `"exportedAt": "2026-12-18T22:37:59-24:00"`},
		{`"config.kubebao.org/export/v1alpha1"`, `"config.kubebao.org/export/v2"`},
		{`"OpenBaoPolicy"`, `"OpenBaoDatabaseConnection"`},
		{`"OpenBaoConnection"`, `"ClusterOpenBaoConnection"`},
		{`"namespace": "platform"`, `"namespace": "../other"`},
		{`"name": "handoff"`, `"name": "elsewhere/secret"`},
		{`"name": "handoff"`, `"name": "handoff", "namespace": "other"`},
		{`"policy": "app-read"`, `"policy": "app-read", "recursive": true`},
		{`"openBaoNamespace": ""`, `"openBaoNamespace": "-tenant"`},
		{`"namespace": "platform"`, `"namespace": "platform", "kindOverride": "OpenBaoDatabaseConnection"`},
		{`"complete": true`, `"complete": true, "Complete": false`},
		{`"path": "sys/policies/acl/app-read"`, `"path": "sys/policies/acl/APP-READ"`},
	} {
		raw := strings.Replace(string(docs["inventory"]), tc.from, tc.to, 1)
		if _, err := adapter.ProjectConfigInventory([]byte(raw), limits); err == nil || strings.Contains(err.Error(), "CANARY") {
			t.Errorf("accepted invalid inventory field %s", tc.from)
		}
	}
	limits.MaxEntries = 1
	over := strings.Replace(string(docs["inventory"]), `"failedReads": []`, `"failedReads": ["one","two"]`, 1)
	var projection *adapter.ProjectionError
	_, err := adapter.ProjectConfigInventory([]byte(over), limits)
	if !errors.As(err, &projection) || projection.Code != adapter.CodeProjectionLimit {
		t.Fatal("expected a projection limit on exclusion counts")
	}
	offset := strings.Replace(string(docs["inventory"]), "22:37:59Z", "23:37:59.125+01:00", 1)
	inventory, err := adapter.ProjectConfigInventory([]byte(offset), limits)
	if err != nil || inventory.ExportedAt.Format(time.RFC3339Nano) != "2026-12-19T22:37:59.125Z" {
		t.Fatal("lost a valid offset or fractional second")
	}
	limits.MaxBytes = len(docs["inventory"]) - 1
	if _, err := adapter.ProjectConfigInventory(docs["inventory"], limits); err == nil {
		t.Fatal("accepted oversized inventory")
	}
	input, options := guardedConfigInput(t, "observe")
	options.MaxAge = options.ReferenceTime.Sub(input.Inventory.ExportedAt)
	equal(t, diagnose.AssessConfig(input, options).State, diagnose.ConfigMatching)
	options.MaxAge--
	equal(t, diagnose.AssessConfig(input, options).Reason, "inventory_stale")
	input.Inventory.Policy, input.Inventory.Items[0].Path = "root", "sys/policies/acl/root"
	if _, ok := input.Inventory.SelectedPolicy(); ok {
		t.Fatal("selected a reserved policy")
	}
}

func TestConfigInventoryHealthReadFailed(t *testing.T) {
	t.Parallel()
	// ExportPolicy cannot set sourceClusterID when sys/health is denied.
	raw := []byte(`{
		"schemaVersion":"config.kubebao.org/export/v1alpha1","sourceClusterID":"","exportedAt":"2026-12-19T22:37:59Z",
		"scope":{"openBaoNamespace":"","policy":"app-read"},"connectionRef":{"kind":"OpenBaoConnection","name":"handoff"},
		"complete":false,"items":[],"skipped":[],"omissions":[],"failedReads":["sys/health"]
	}`)
	inventory, err := adapter.ProjectConfigInventory(raw, adapter.DefaultProjectionLimits())
	if err != nil {
		t.Fatal(err)
	}
	equal(t, inventory.FailedReads, 1)
	input, options := guardedConfigInput(t, "observe")
	input.Inventory = inventory
	equal(t, diagnose.AssessConfig(input, options).Reason, "inventory_incomplete")
}
