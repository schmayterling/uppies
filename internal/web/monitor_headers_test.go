package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestHTTPMonitorHeadersInTheForm(t *testing.T) {
	s := newSite(t)
	form := url.Values{
		"name": {"status"}, "kind": {"http"}, "target": {"https://status.example.test"},
		"interval_s": {"60"}, "timeout_s": {"5"}, "retries": {"2"}, "retry_interval_s": {"20"},
		"recovery_checks": {"2"}, "http_headers": {`{"Origin":null}`},
	}
	if resp := s.post(t, s.admin, "/admin/monitors", form, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("a null header value: got %d, want 422", resp.StatusCode)
	}
	const headers = `{"Origin":"https://origin.example.test"}`
	form.Set("http_headers", headers)
	if resp := s.post(t, s.admin, "/admin/monitors", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save request headers: got %d, want 303", resp.StatusCode)
	}
	status, body := s.get(t, s.admin, "/admin/monitors/1")
	if status != http.StatusOK || !strings.Contains(body, "https://origin.example.test") {
		t.Fatalf("edit monitor: got %d, want 200 with the saved headers", status)
	}
}

func TestHTTPMonitorHeadersAreWriteOnly(t *testing.T) {
	s := newSite(t)
	token := createAPIToken(t, s, "monitors:read", "monitors:create", "monitors:update")
	const headers = `{"CF-Access-Client-Secret":"test-header-value"}`
	input := `{"name":"API","target":"https://api.example.test","http_headers":` + headers + `}`
	s.api(t, http.MethodPost, "/monitors", token, input, http.StatusCreated)
	path := "/monitors/1"
	_, body := s.api(t, http.MethodGet, path, token, "", http.StatusOK)
	if strings.Contains(body, "http_headers") || strings.Contains(body, "test-header-value") {
		t.Fatal("the API read exposed the saved request headers")
	}
	invalid := `{"http_headers":{"Origin":"https://example.test\r\nX-Other: yes"}}`
	s.api(t, http.MethodPatch, path, token, invalid, http.StatusUnprocessableEntity)
	s.api(t, http.MethodPatch, path, token, `{"name":"renamed"}`, http.StatusNoContent)
	m, err := s.store.Monitor(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if m.HTTPHeaders != headers {
		t.Fatal("an unrelated patch did not keep the request headers")
	}
	s.api(t, http.MethodPatch, path, token, `{"target":"https://other.example.test"}`, http.StatusNoContent)
	m, err = s.store.Monitor(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if m.HTTPHeaders != "" {
		t.Fatal("retargeting an HTTP monitor carried its old headers to the new target")
	}
}
