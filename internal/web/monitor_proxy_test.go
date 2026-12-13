package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestSOCKSProxyInTheMonitorForm(t *testing.T) {
	s := newSite(t)
	form := url.Values{
		"name": {"status"}, "kind": {"http"}, "target": {"http://status.example.test"},
		"interval_s": {"60"}, "timeout_s": {"5"}, "retries": {"2"}, "retry_interval_s": {"20"},
		"recovery_checks": {"2"}, "socks_proxy": {"http://proxy.example.test:8080"},
	}
	if resp := s.post(t, s.admin, "/admin/monitors", form, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("an HTTP proxy in the SOCKS field: got %d, want 422", resp.StatusCode)
	}
	const proxy = "socks5h://proxy.example.test:1080"
	form.Set("socks_proxy", proxy)
	if resp := s.post(t, s.admin, "/admin/monitors", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("a SOCKS proxy: got %d, want 303", resp.StatusCode)
	}
	status, body := s.get(t, s.admin, "/admin/monitors/1")
	if status != http.StatusOK || !strings.Contains(body, proxy) {
		t.Fatalf("edit monitor: got %d, want 200 with the saved proxy", status)
	}
}

func TestSOCKSProxyAPIRoutingChangesClearPrivateSettings(t *testing.T) {
	s := newSite(t)
	token := createAPIToken(t, s, "monitors:read", "monitors:create", "monitors:update")
	const proxy = "socks5://user:fixture@proxy.example.test:1080"
	target := `"target":"http://api.example.test"`
	body := `{"name":"API",` + target + `,"socks_proxy":"` + proxy + `","http_headers":{"Authorization":"fixture"}}`
	s.api(t, http.MethodPost, "/monitors", token, body, http.StatusCreated)
	const path = "/monitors/1"
	_, result := s.api(t, http.MethodGet, path, token, "", http.StatusOK)
	if strings.Contains(result, "socks_proxy") || strings.Contains(result, "fixture") {
		t.Fatal("the API exposed the proxy URL")
	}
	s.api(t, http.MethodPatch, path, token, `{"name":"renamed"}`, http.StatusNoContent)
	m, err := s.store.Monitor(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if m.SOCKSProxy != proxy {
		t.Fatal("an unrelated patch cleared the saved proxy")
	}
	sameProxy := `{"socks_proxy":"` + proxy + `"}`
	s.api(t, http.MethodPatch, path, token, sameProxy, http.StatusUnprocessableEntity)
	changeProxy := `"socks_proxy":"socks5://other.example.test"`
	s.api(t, http.MethodPatch, path, token, `{`+changeProxy+`}`, http.StatusUnprocessableEntity)
	s.api(t, http.MethodPatch, path, token, `{`+target+`,`+changeProxy+`}`, http.StatusNoContent)
	m, err = s.store.Monitor(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if m.HTTPHeaders != "" || m.SOCKSProxy != "socks5://other.example.test" {
		t.Fatal("changing proxy did not replace routing and clear the old headers")
	}
	s.api(t, http.MethodPatch, path, token, `{"target":"http://other.example.test"}`, http.StatusNoContent)
	m, err = s.store.Monitor(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if m.SOCKSProxy != "" {
		t.Fatal("changing the target carried over the private proxy")
	}
}
