package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestOnlyHTTPMonitorsCanIgnoreTLSErrors(t *testing.T) {
	ctx := context.Background()
	s := newSite(t)
	form := url.Values{
		"name": {"self-signed"}, "kind": {"http"}, "target": {"https://nas.example.test"}, "ignore_tls_errors": {"on"},
		"interval_s": {"60"}, "timeout_s": {"5"}, "retries": {"2"}, "retry_interval_s": {"20"}, "recovery_checks": {"2"},
	}
	if resp := s.post(t, s.admin, "/admin/monitors", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create an http monitor: got %d, want 303", resp.StatusCode)
	}
	form.Set("name", "database")
	form.Set("kind", "tcp")
	form.Set("target", "db.example.test:5432")
	if resp := s.post(t, s.admin, "/admin/monitors", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create a tcp monitor: got %d, want 303", resp.StatusCode)
	}
	monitors, err := s.store.Monitors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ignoring := map[string]bool{}
	for _, m := range monitors {
		ignoring[m.Name] = m.IgnoreTLSErrors
	}
	if !ignoring["self-signed"] || ignoring["database"] {
		t.Fatalf("from the form, got ignore TLS errors %v, want only the http monitor", ignoring)
	}

	token := createAPIToken(t, s, "monitors:read", "monitors:create", "monitors:update")
	s.api(t, http.MethodPost, "/monitors", token, `{"name":"API","target":"https://api.example.test","ignore_tls_errors":true}`, http.StatusCreated)
	_, body := s.api(t, http.MethodGet, "/monitors/3", token, "", http.StatusOK)
	if !strings.Contains(body, `"ignore_tls_errors":true`) {
		t.Fatal("an api read does not show that the monitor ignores TLS errors")
	}
	s.api(t, http.MethodPatch, "/monitors/2", token, `{"ignore_tls_errors":true}`, http.StatusUnprocessableEntity)
	s.api(t, http.MethodPatch, "/monitors/3", token, `{"kind":"dns","target":"api.example.test"}`, http.StatusNoContent)
	_, body = s.api(t, http.MethodGet, "/monitors/3", token, "", http.StatusOK)
	if !strings.Contains(body, `"ignore_tls_errors":false`) {
		t.Fatal("changing to a dns monitor kept the TLS setting")
	}
}
