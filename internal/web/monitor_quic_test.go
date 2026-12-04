package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestQUICMonitorInTheFormAndAPI(t *testing.T) {
	s := newSite(t)
	form := url.Values{
		"name": {"edge"}, "kind": {"quic"}, "target": {"quic://edge.example.test:443?alpn=monitor"},
		"interval_s": {"60"}, "timeout_s": {"5"}, "retries": {"2"}, "retry_interval_s": {"20"},
		"recovery_checks": {"2"}, "ignore_tls_errors": {"on"},
	}
	if resp := s.post(t, s.admin, "/admin/monitors", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create a QUIC monitor: got %d, want 303", resp.StatusCode)
	}
	m, err := s.store.Monitor(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != "quic" || m.Target != form.Get("target") || !m.IgnoreTLSErrors {
		t.Fatal("the form did not save the QUIC kind, target and TLS option")
	}

	token := createAPIToken(t, s, "monitors:read", "monitors:create", "monitors:update")
	invalid := `{"name":"API","kind":"quic","target":"edge.example.test:65536"}`
	s.api(t, http.MethodPost, "/monitors", token, invalid, http.StatusUnprocessableEntity)
	s.api(t, http.MethodPost, "/monitors", token, `{"name":"API","kind":"quic","target":"edge.example.test:443"}`, http.StatusCreated)
	s.api(t, http.MethodPatch, "/monitors/2", token, `{"ignore_tls_errors":true}`, http.StatusNoContent)
	_, body := s.api(t, http.MethodGet, "/monitors/2", token, "", http.StatusOK)
	if !strings.Contains(body, `"kind":"quic"`) || !strings.Contains(body, `"ignore_tls_errors":true`) {
		t.Fatal("the API did not report the saved QUIC kind and TLS option")
	}
}
