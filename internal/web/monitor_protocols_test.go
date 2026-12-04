package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestApplicationMonitorsInTheFormAndAPI(t *testing.T) {
	s := newSite(t)
	form := url.Values{
		"name": {"mail"}, "kind": {"smtp"}, "target": {"smtps://mail.example.test:465"},
		"interval_s": {"60"}, "timeout_s": {"5"}, "retries": {"2"}, "retry_interval_s": {"20"},
		"recovery_checks": {"2"}, "ignore_tls_errors": {"on"},
	}
	if resp := s.post(t, s.admin, "/admin/monitors", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create an SMTP monitor: got %d, want 303", resp.StatusCode)
	}
	m, err := s.store.Monitor(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != "smtp" || m.Target != form.Get("target") || !m.IgnoreTLSErrors {
		t.Fatal("the form did not save the SMTP kind, target and TLS option")
	}

	token := createAPIToken(t, s, "monitors:read", "monitors:create")
	for _, kind := range []string{"smtp", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			bad := fmt.Sprintf(`{"name":"API","kind":%q,"target":"host.example.test:0"}`, kind)
			s.api(t, http.MethodPost, "/monitors", token, bad, http.StatusUnprocessableEntity)
			good := fmt.Sprintf(`{"name":"API","kind":%q,"target":"host.example.test:5432"}`, kind)
			loc, _ := s.api(t, http.MethodPost, "/monitors", token, good, http.StatusCreated)
			path := strings.TrimPrefix(loc.Get("Location"), "/api/v1")
			_, body := s.api(t, http.MethodGet, path, token, "", http.StatusOK)
			if !strings.Contains(body, `"kind":"`+kind+`"`) {
				t.Fatalf("the API did not report the saved %s monitor", kind)
			}
		})
	}
}
