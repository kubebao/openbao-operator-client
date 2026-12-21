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
