package collect_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kubebao/openbao-operator-client/adapter"
	"github.com/kubebao/openbao-operator-client/collect"
	"github.com/kubebao/openbao-operator-client/evidence"
)

func TestConfigNamedReads(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet ||
			r.URL.RequestURI() != "/prefix/apis/config.kubebao.org/v1alpha1/namespaces/team/openbaopolicies/app" {
			t.Errorf("unexpected config request %s %s", r.Method, r.URL)
		}
		writeBody(t, w, `{"apiVersion":"config.kubebao.org/v1alpha1","kind":"OpenBaoPolicy",
			"metadata":{"name":"app","namespace":"team","uid":"original","generation":1,"annotations":{"extra":"CANARY"}},
			"spec":{"connectionRef":{"kind":"OpenBaoConnection","name":"default"},"deletionPolicy":"Retain","hcl":"CANARY"},
			"status":{"warnings":["CANARY"],"conditions":[{"type":"Ready","status":"True","reason":"CANARY","message":"CANARY"}]}}`)
	})
	req := request()
	req.Contract = adapter.ConfigV1Alpha1
	req.Scope.Group, req.Scope.Resource, req.Scope.Selector = "config.kubebao.org", "openbaopolicies", ""
	if _, err := client.ConfigPolicy(t.Context(), req); !errors.Is(err, collect.ErrInvalidRequest) {
		t.Fatal("policy LIST was allowed")
	}
	req.Scope.Resource = "openbaoconnections"
	if _, err := client.ConfigConnection(t.Context(), req); !errors.Is(err, collect.ErrInvalidRequest) {
		t.Fatal("connection LIST was allowed")
	}
	req.Scope.Resource, req.Scope.Name, req.Scope.Action = "openbaopolicies", "app", evidence.ReadGet
	wrong := req
	wrong.Contract = adapter.KubeBaoV1Alpha1
	if _, err := client.ConfigPolicy(t.Context(), wrong); !errors.Is(err, collect.ErrInvalidRequest) {
		t.Fatal("accepted lifecycle contract")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := client.ConfigPolicy(cancelled, req)
	if err != nil || result.Collection.Outcome != evidence.CollectionCancelled || calls.Load() != 0 {
		t.Fatal("invalid or cancelled requests reached the transport")
	}
	for _, tc := range []struct {
		uid   string
		limit int
		want  evidence.CollectionOutcome
	}{
		{"original", 4096, evidence.CollectionComplete},
		{"other", 4096, evidence.CollectionReplaced},
		{"", 32, evidence.CollectionSizeLimit},
	} {
		req.ExpectedUID, req.Limits.MaxResponseBytes = tc.uid, tc.limit
		result, err := client.ConfigPolicy(t.Context(), req)
		if err != nil || result.Collection.Outcome != tc.want || result.Requests != 1 {
			t.Fatalf("got %s, error %v, want %s", result.Collection.Outcome, err, tc.want)
		}
		encoded, err := json.Marshal(result)
		if err != nil || strings.Contains(string(encoded), "CANARY") {
			t.Fatal("unapproved policy data retained")
		}
	}
}

func configListRequest(resource string) collect.Request {
	req := request()
	req.Contract = adapter.ConfigV1Alpha1
	req.Scope.Group, req.Scope.Resource, req.Scope.Selector = "config.kubebao.org", resource, ""
	req.Limits.PageSize = 1
	return req
}

func policyPage(name, token string) string {
	return fmt.Sprintf(`{"apiVersion":"config.kubebao.org/v1alpha1","kind":"OpenBaoPolicyList",
		"metadata":{"resourceVersion":"42","continue":%q},"items":[
		{"metadata":{"namespace":"team","name":%q,"uid":%q,"generation":1},
		"spec":{"connectionRef":{"kind":"OpenBaoConnection","name":"default"},"deletionPolicy":"Retain","hcl":"HCL_CANARY"},
		"status":{"conditions":[{"type":"Ready","status":"False","reason":"RequestFailed","message":"MSG_CANARY"}]}}]}`,
		token, name, "uid-"+name)
}

func TestConfigPolicyListPreservesAdmittedPages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		status, pages, count int
		want                 evidence.CollectionOutcome
	}{
		{"complete", 200, 2, 2, evidence.CollectionComplete},
		{"denied", 403, 2, 1, evidence.CollectionDenied},
		{"truncated", 200, 1, 1, evidence.CollectionPageLimit},
		{"malformed", 200, 2, 1, evidence.CollectionInvalid},
		{"duplicate", 200, 2, 1, evidence.CollectionInvalid},
		{"wrong namespace", 200, 2, 1, evidence.CollectionInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				query := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != "/prefix/apis/config.kubebao.org/v1alpha1/namespaces/team/openbaopolicies" ||
					query.Get("limit") != "1" || n > 2 {
					t.Error("policy LIST expanded scope")
				}
				if n == 1 {
					writeBody(t, w, policyPage("z", "CONTINUE_CANARY"))
					return
				}
				if query.Get("continue") != "CONTINUE_CANARY" {
					t.Error("wrong continuation")
				}
				w.WriteHeader(tc.status)
				body := policyPage("a", "")
				switch tc.name {
				case "denied":
					body = "API_CANARY"
				case "malformed":
					body = "{"
				case "duplicate":
					body = policyPage("z", "")
				case "wrong namespace":
					body = strings.Replace(body, `"team"`, `"foreign"`, 1)
				}
				writeBody(t, w, body)
			})
			req := configListRequest("openbaopolicies")
			req.Limits.MaxPages = tc.pages
			result, err := client.ConfigPolicies(t.Context(), req)
			if err != nil || result.Requests != tc.pages || result.Collection.Outcome != tc.want ||
				result.Collection.Items != tc.count || len(result.Observations) != tc.count {
				t.Fatalf(
					"outcome %s, %d items, %d requests, error %v",
					result.Collection.Outcome,
					len(result.Observations),
					result.Requests,
					err,
				)
			}
			last := result.Observations[tc.count-1]
			if last.Reference.Identity.Name != "z" || last.ReadyReason != "RequestFailed" {
				t.Fatal("lost the first page or its structured failure")
			}
			encoded, err := json.Marshal(result)
			if err != nil || strings.Contains(string(encoded), "CANARY") {
				t.Fatal("unapproved list data retained")
			}
		})
	}
}

func TestConfigListSelectionAndAbsence(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/prefix/apis/config.kubebao.org/v1alpha1/openbaoconnections?limit=1" {
			t.Error("unexpected connection LIST scope")
		}
		const prefix = `{"kind":"OpenBaoConnectionList","apiVersion":"config.kubebao.org/v1alpha1",
			"metadata":{"resourceVersion":"12"},"items":[`
		switch n {
		case 1:
			writeBody(t, w, prefix+`]}`)
		case 2:
			http.Error(w, "API_CANARY", http.StatusForbidden)
		default:
			writeBody(t, w, prefix+`{"metadata":{"namespace":"team","uid":"uid-1","name":"auth"},
				"spec":{"defaultDriftPolicy":"Observe","address":"ADDR_CANARY","auth":{"role":"ROLE_CANARY"}},
				"status":{"conditions":[{"type":"Ready","status":"False","reason":"LoginFailed","message":"MSG_CANARY"}]}}]}`)
		}
	})
	req := configListRequest("openbaopolicies")
	req.Scope.Action, req.Scope.Name = evidence.ReadGet, "policy"
	if _, err := client.ConfigPolicies(t.Context(), req); !errors.Is(err, collect.ErrInvalidRequest) {
		t.Fatal("allowed policy GET through LIST")
	}
	req.Scope.Resource = "openbaoconnections"
	if _, err := client.ConfigConnections(t.Context(), req); !errors.Is(err, collect.ErrInvalidRequest) {
		t.Fatal("allowed connection GET through LIST")
	}
	req.Scope.Action, req.Scope.Name, req.Scope.Namespace = evidence.ReadList, "", ""
	if _, err := client.ConfigConnections(t.Context(), req); !errors.Is(err, collect.ErrInvalidRequest) || calls.Load() != 0 {
		t.Fatal("implicit all-namespace LIST")
	}
	req.AllowAllNamespaces = true
	empty, err := client.ConfigConnections(t.Context(), req)
	if err != nil || !empty.Collection.AbsenceConfirmed() || len(empty.Observations) != 0 {
		t.Fatal("missed empty successful list")
	}
	denied, err := client.ConfigConnections(t.Context(), req)
	if err != nil || denied.Collection.AbsenceConfirmed() || denied.Collection.Outcome != evidence.CollectionDenied {
		t.Fatal("denied list became empty")
	}
	got, err := client.ConfigConnections(t.Context(), req)
	if err != nil || len(got.Observations) != 1 || got.Observations[0].DefaultDriftPolicy != evidence.Observe ||
		got.Observations[0].ReadyReason != "LoginFailed" {
		t.Fatal("lost connection status")
	}
	encoded, err := json.Marshal(got)
	if err != nil || strings.Contains(string(encoded), "CANARY") {
		t.Fatal("connection LIST retained private data")
	}
}

func mixedPolicyPage(next string) string {
	page := policyPage("app", next)
	shared := strings.Replace(policyPage("shared", ""), "OpenBaoConnection", "ClusterOpenBaoConnection", 1)
	slash := strings.Replace(policyPage("slash", ""), `"spec":{`, `"spec":{"openBaoNamespace":"team/",`, 1)
	row := func(page string) string {
		_, items, _ := strings.Cut(page, `"items":[`)
		return strings.TrimSuffix(items, "]}")
	}
	return strings.TrimSuffix(page, "]}") + "," + row(slash) + "," + row(shared) + "]}"
}

func TestMixedPolicyPages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		outcome evidence.CollectionOutcome
		items   int
	}{
		{"complete pagination", evidence.CollectionPartial, 4},
		{"denied later", evidence.CollectionDenied, 3},
		{"duplicate rejected name", evidence.CollectionInvalid, 3},
		{"duplicate rejected uid", evidence.CollectionInvalid, 3},
		{"version change", evidence.CollectionInvalid, 3},
		{"candidate bound", evidence.CollectionSizeLimit, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("continue") == "" {
					writeBody(t, w, mixedPolicyPage("TOKEN_CANARY"))
					return
				}
				page := policyPage("next", "")
				switch tc.name {
				case "denied later":
					http.Error(w, "API_CANARY", http.StatusForbidden)
					return
				case "duplicate rejected name":
					page = strings.Replace(page, `"next"`, `"shared"`, 1)
				case "duplicate rejected uid":
					page = strings.Replace(page, "uid-next", "uid-slash", 1)
				case "version change":
					page = strings.Replace(page, `"42"`, `"44"`, 1)
				}
				writeBody(t, w, page)
			})
			req := configListRequest("openbaopolicies")
			req.Limits.PageSize = 3
			if tc.name == "candidate bound" {
				req.Limits.MaxCandidates = 3
			}
			got, err := client.ConfigPolicies(t.Context(), req)
			read := got.Collection
			if err != nil || read.Validate() != nil || read.Outcome != tc.outcome || read.Items != tc.items ||
				len(got.Observations) != tc.items-2 || len(read.Rejections) != 2 || read.AbsenceConfirmed() ||
				read.Rejections[0].Reference.Identity.Name != "shared" || read.Rejections[0].Reason != evidence.UnsupportedConnectionRef ||
				read.Rejections[1].Reference.Identity.Name != "slash" || read.Rejections[1].Reason != evidence.UnsupportedOpenBaoNamespace {
				t.Fatalf("unexpected coverage %s, %d candidates, %d exclusions", read.Outcome, read.Items, len(read.Rejections))
			}
			size := 0
			for _, value := range got.Observations {
				data, _ := json.Marshal(value)
				size += len(data)
			}
			for _, value := range read.Rejections {
				data, _ := json.Marshal(value)
				size += len(data)
			}
			data, err := json.Marshal(got)
			if size != got.RetainedBytes || err != nil || strings.Contains(string(data), "CANARY") {
				t.Fatal("incorrect or unsafe retention")
			}
		})
	}
}

func TestMixedPageStillFailsClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, from, to string }{
		{"scope", `"namespace":"team","name":"shared"`, `"namespace":"foreign","name":"shared"`},
		{"uid", "uid-shared", "uid-app"},
		{"name", `"name":"slash"`, `"name":"app"`},
		{"invalid reference", "uid-slash", "bad/uid"},
		{"unsafe namespace", `"openBaoNamespace":"team/"`, `"openBaoNamespace":"../team/"`},
		{"ambiguous reference", `"ClusterOpenBaoConnection"`, `"ClusterOpenBaoConnection","namespace":"other"`},
		{"kind", `"OpenBaoPolicyList"`, `"OpenBaoConnectionList"`},
		{"invalid envelope", `"resourceVersion":"42"`, `"resourceVersion":null`},
		{"duplicate key", `"uid":"uid-slash"`, `"uid":"uid-slash","uid":"other"`},
		{"bad comparison", `"status":{`, `"status":{"comparison":{"unknown":"CANARY"},`},
		{"invalid condition", `"conditions":[`, `"conditions":[null,`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.ReplaceAll(mixedPolicyPage(""), tc.from, tc.to)
			client := testClient(t, func(w http.ResponseWriter, _ *http.Request) { writeBody(t, w, body) })
			got, err := client.ConfigPolicies(t.Context(), configListRequest("openbaopolicies"))
			if err != nil || got.Collection.Outcome != evidence.CollectionInvalid ||
				got.Collection.Items != 0 ||
				len(got.Observations)+len(got.Collection.Rejections) != 0 ||
				got.RetainedBytes != 0 {
				t.Fatal("unsafe page admitted")
			}
		})
	}
}

func TestMixedConnectionListAndLimits(t *testing.T) {
	t.Parallel()
	const bad = `{"metadata":{"namespace":"team","name":"other","uid":"uid-other"},"spec":{"defaultDriftPolicy":"CANARY"}}`
	const good = `{"metadata":{"namespace":"team","name":"default","uid":"uid-default"},"spec":{}}`
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		rows := bad
		if r.URL.Query().Get("limit") == "2" {
			rows += "," + good
		}
		writeBody(
			t,
			w,
			`{"apiVersion":"config.kubebao.org/v1alpha1","kind":"OpenBaoConnectionList",`+
				`"metadata":{"resourceVersion":"1"},"items":[`+rows+`]}`,
		)
	})
	req := configListRequest("openbaoconnections")
	for _, n := range []int{1, 2} {
		req.Limits.PageSize = n
		got, err := client.ConfigConnections(t.Context(), req)
		read := got.Collection
		if err != nil || read.Validate() != nil || read.Outcome != evidence.CollectionPartial || read.AbsenceConfirmed() ||
			len(got.Observations) != n-1 || read.Items != n || len(read.Rejections) != 1 ||
			read.Rejections[0].Reason != evidence.UnsupportedDriftPolicy {
			t.Fatal("lost unsupported connection")
		}
		raw, err := json.Marshal(got)
		if err != nil || strings.Contains(string(raw), "CANARY") {
			t.Fatal("copied unknown mode")
		}
	}
	req.Limits.PageSize = 1
	req.Limits.MaxRetainedBytes = 1
	got, err := client.ConfigConnections(t.Context(), req)
	if err != nil || got.Collection.Outcome != evidence.CollectionSizeLimit || got.Collection.Items != 0 ||
		len(got.Collection.Rejections) != 0 {
		t.Fatal("retained oversized page")
	}
}

func TestConfigFirstMissAndPinnedDeletion(t *testing.T) {
	t.Parallel()
	client := testClient(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "CANARY", http.StatusNotFound) })
	for uid, want := range map[string]evidence.CollectionOutcome{"": evidence.CollectionNotFound, "old": evidence.CollectionDeleted} {
		req := configListRequest("openbaopolicies")
		req.Scope.Action, req.Scope.Name, req.ExpectedUID = evidence.ReadGet, "app", uid
		got, err := client.ConfigPolicy(t.Context(), req)
		if err != nil || got.Collection.Outcome != want || got.Collection.Validate() != nil {
			t.Fatal("wrong policy 404 classification")
		}
		req.Scope.Resource = "openbaoconnections"
		connection, err := client.ConfigConnection(t.Context(), req)
		if err != nil || connection.Collection.Outcome != want {
			t.Fatal("wrong connection 404 classification")
		}
	}
}

func TestLifecycleListsRemainAtomic(t *testing.T) {
	t.Parallel()
	for _, contract := range []adapter.Contract{adapter.OpenBaoV1Alpha1, adapter.KubeBaoV1Alpha1} {
		for _, bad := range []string{
			`{"metadata":{"namespace":"team","name":"one","uid":"two"}}`,
			`{"metadata":{"namespace":"team","name":"two","uid":"one"}}`,
			`{"kind":"OpenBaoPolicy","metadata":{"namespace":"team","name":"two","uid":"two"}}`,
			`{"metadata":{"namespace":"team","name":"two"}}`,
		} {
			client := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
				writeBody(t, w, strings.Replace(list("", "1", object("one"), bad), "openbao.org/v1alpha1", string(contract), 1))
			})
			req := request()
			req.Contract = contract
			req.Scope.Group, _, _ = strings.Cut(string(contract), "/")
			got, err := client.Clusters(t.Context(), req)
			if err != nil || got.Collection.Outcome != evidence.CollectionInvalid || got.Collection.Items != 0 ||
				len(got.Observations)+len(got.Collection.Rejections) != 0 {
				t.Fatal("unsafe lifecycle list admitted")
			}
		}
	}
}

func TestExcludedRowStillRequiresValidStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status string
		want   evidence.CollectionOutcome
	}{
		{`"comparison":{"unrecognized":"CANARY"}`, evidence.CollectionInvalid},
		{`"problem":{"source":"OpenBao","stage":"Verify","code":"CANARY"}`, evidence.CollectionInvalid},
		{`"lastWrite":{"message":"CANARY"}`, evidence.CollectionInvalid},
		{`"conditions":[{"type":"Ready","status":"False"},{"type":"Stalled","status":"True"}]`, evidence.CollectionSizeLimit},
	} {
		client := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
			// Only the third row has a cluster-scoped reference.
			head, tail, _ := strings.Cut(mixedPolicyPage(""), "ClusterOpenBaoConnection")
			row, _, _ := strings.Cut(tail, `"status":{`)
			writeBody(t, w, head+"ClusterOpenBaoConnection"+row+`"status":{`+tc.status+`}}]}`)
		})
		req := configListRequest("openbaopolicies")
		req.Projection.MaxConditions = 1
		got, err := client.ConfigPolicies(t.Context(), req)
		if err != nil || got.Collection.Outcome != tc.want || got.Collection.Items != 0 ||
			len(got.Observations)+len(got.Collection.Rejections) != 0 {
			t.Fatalf("malformed status yielded %s", got.Collection.Outcome)
		}
	}
}

func TestGuardedPolicyListRetainsCoverage(t *testing.T) {
	t.Parallel()
	row := func(name, decision string) string {
		_, items, _ := strings.Cut(policyPage(name, ""), `"items":[`)
		return strings.Replace(strings.TrimSuffix(items, "]}"), `"status":{`, `"status":{"enforcement":`+decision+",", 1)
	}
	body := strings.TrimSuffix(policyPage("legacy", ""), "]}") + "," +
		row("future", `{"state":"FUTURE_CANARY","reason":"CANARY"}`) + "," +
		row("malformed", `{"state":"Established","reason":"Verified","inputDigest":"CANARY"}`) + "]}"
	client := testClient(t, func(w http.ResponseWriter, _ *http.Request) { writeBody(t, w, body) })
	req := configListRequest("openbaopolicies")
	req.Limits.PageSize = 3
	got, err := client.ConfigPolicies(t.Context(), req)
	read := got.Collection
	if err != nil || read.Validate() != nil || read.Outcome != evidence.CollectionPartial || read.Items != 3 ||
		len(got.Observations) != 1 || got.Observations[0].Reference.Identity.Name != "legacy" ||
		len(read.Rejections) != 2 || read.Rejections[0].Reason != evidence.UnsupportedEnforcement ||
		read.Rejections[1].Reason != evidence.InvalidEnforcement || read.AbsenceConfirmed() {
		t.Fatal("lost guarded policy list coverage")
	}
	data, err := json.Marshal(got)
	if err != nil || strings.Contains(string(data), "CANARY") {
		t.Fatal("unsafe decision content reached list")
	}
	req.Limits.MaxRetainedBytes = 1
	got, err = client.ConfigPolicies(t.Context(), req)
	if err != nil || got.Collection.Outcome != evidence.CollectionSizeLimit || got.Collection.Items != 0 {
		t.Fatal("mixed decision page bypassed the byte bound")
	}
}
