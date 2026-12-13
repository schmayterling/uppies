package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestAnHTTPMonitorCanSendHEADWithoutAKeyword(t *testing.T) {
	ctx := context.Background()
	s := newSite(t)
	form := url.Values{
		"name": {"status"}, "kind": {"http"}, "target": {"https://status.example.test"}, "http_method": {"HEAD"},
		"keyword": {"ok"}, "interval_s": {"60"}, "timeout_s": {"5"}, "retries": {"2"}, "retry_interval_s": {"20"},
		"recovery_checks": {"2"},
	}
	resp, err := s.admin.PostForm(s.server.URL+"/admin/monitors", form)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("HEAD with a keyword from the form: got %d, want 422", resp.StatusCode)
	}
	form.Del("keyword")
	if resp := s.post(t, s.admin, "/admin/monitors", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("HEAD from the form: got %d, want 303", resp.StatusCode)
	}
	m, err := s.store.Monitor(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if m.HTTPMethod != http.MethodHead {
		t.Fatalf("the form saved method %q, want HEAD", m.HTTPMethod)
	}

	token := createAPIToken(t, s, "monitors:read", "monitors:create", "monitors:update")
	s.api(t, http.MethodPost, "/monitors", token, `{"name":"API","target":"https://api.example.test"}`, http.StatusCreated)
	_, body := s.api(t, http.MethodGet, "/monitors/2", token, "", http.StatusOK)
	if !strings.Contains(body, `"http_method":"GET"`) {
		t.Fatal("a new api monitor does not default to GET")
	}
	s.api(t, http.MethodPatch, "/monitors/2", token, `{"http_method":"POST"}`, http.StatusUnprocessableEntity)
	s.api(t, http.MethodPatch, "/monitors/2", token, `{"http_method":"HEAD","keyword":"ok"}`, http.StatusUnprocessableEntity)
	s.api(t, http.MethodPatch, "/monitors/2", token, `{"kind":"tcp","target":"db.example.test:5432","http_method":"HEAD"}`, http.StatusUnprocessableEntity)
	s.api(t, http.MethodPatch, "/monitors/2", token, `{"http_method":"HEAD"}`, http.StatusNoContent)
	_, body = s.api(t, http.MethodGet, "/monitors/2", token, "", http.StatusOK)
	if !strings.Contains(body, `"http_method":"HEAD"`) {
		t.Fatal("an api read does not show the HEAD method")
	}
	s.api(t, http.MethodPatch, "/monitors/2", token, `{"kind":"dns","target":"api.example.test"}`, http.StatusNoContent)
	_, body = s.api(t, http.MethodGet, "/monitors/2", token, "", http.StatusOK)
	if !strings.Contains(body, `"http_method":"GET"`) {
		t.Fatal("changing to a dns monitor kept the HEAD method")
	}
}
