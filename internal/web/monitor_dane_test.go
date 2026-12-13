package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestDANEInTheMonitorForm(t *testing.T) {
	s := newSite(t)
	form := url.Values{
		"name": {"pinned"}, "kind": {"http"}, "target": {"http://pinned.example.test"}, "dane": {"on"},
		"interval_s": {"60"}, "timeout_s": {"5"}, "retries": {"2"}, "retry_interval_s": {"20"}, "recovery_checks": {"2"},
	}
	refused := []struct {
		name, target, ignoreTLSErrors, problem string
	}{
		{"an http target", "http://pinned.example.test", "", "dane needs an https target."},
		{"ignoring tls errors", "https://pinned.example.test", "on", "dane and ignore tls errors cannot be on together."},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			form.Set("target", tt.target)
			form.Set("ignore_tls_errors", tt.ignoreTLSErrors)
			resp, err := s.admin.PostForm(s.server.URL+"/admin/monitors", form)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if err := resp.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), tt.problem) {
				t.Fatalf("got %d, want 422 with %q", resp.StatusCode, tt.problem)
			}
		})
	}

	form.Set("target", "https://pinned.example.test")
	form.Del("ignore_tls_errors")
	if resp := s.post(t, s.admin, "/admin/monitors", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create an https monitor with dane: got %d, want 303", resp.StatusCode)
	}
	m, err := s.store.Monitor(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !m.DANE {
		t.Fatal("the form did not save dane")
	}
	form.Set("kind", "dns")
	form.Set("target", "pinned.example.test")
	if resp := s.post(t, s.admin, "/admin/monitors/1", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("change to a dns monitor: got %d, want 303", resp.StatusCode)
	}
	m, err = s.store.Monitor(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if m.DANE {
		t.Fatal("changing to a dns monitor kept dane")
	}
}

func TestDANEInTheAPI(t *testing.T) {
	s := newSite(t)
	token := createAPIToken(t, s, "monitors:read", "monitors:create", "monitors:update")
	s.api(t, http.MethodPost, "/monitors", token, `{"name":"plain","target":"http://plain.example.test","dane":true}`,
		http.StatusUnprocessableEntity)
	s.api(t, http.MethodPost, "/monitors", token,
		`{"name":"both","target":"https://both.example.test","dane":true,"ignore_tls_errors":true}`, http.StatusUnprocessableEntity)
	s.api(t, http.MethodPost, "/monitors", token, `{"name":"dns","kind":"dns","target":"dns.example.test","dane":true}`,
		http.StatusUnprocessableEntity)
	s.api(t, http.MethodPost, "/monitors", token, `{"name":"pinned","target":"https://pinned.example.test","dane":true}`,
		http.StatusCreated)
	_, body := s.api(t, http.MethodGet, "/monitors/1", token, "", http.StatusOK)
	if !strings.Contains(body, `"dane":true`) {
		t.Fatal("an api read does not show that the monitor validates with dane")
	}
	s.api(t, http.MethodPatch, "/monitors/1", token, `{"ignore_tls_errors":true}`, http.StatusUnprocessableEntity)
	s.api(t, http.MethodPatch, "/monitors/1", token, `{"target":"http://pinned.example.test"}`, http.StatusUnprocessableEntity)
	s.api(t, http.MethodPatch, "/monitors/1", token, `{"kind":"tcp","target":"pinned.example.test:443"}`, http.StatusNoContent)
	_, body = s.api(t, http.MethodGet, "/monitors/1", token, "", http.StatusOK)
	if !strings.Contains(body, `"dane":false`) {
		t.Fatal("changing to a tcp monitor kept dane")
	}
}
