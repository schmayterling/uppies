package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestHTTPMonitorStatusCodesInTheForm(t *testing.T) {
	s := newSite(t)
	form := url.Values{
		"name": {"status"}, "kind": {"http"}, "target": {"https://status.example.test"},
		"interval_s": {"60"}, "timeout_s": {"5"}, "retries": {"2"}, "retry_interval_s": {"20"},
		"recovery_checks": {"2"}, "accepted_status_codes": {"503-501"},
	}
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
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `id="accepted-status-codes-problem"`) {
		t.Fatalf("reversed status range: got %d, want 422 with a field error", resp.StatusCode)
	}

	form.Set("accepted_status_codes", "204, 501-503")
	if resp := s.post(t, s.admin, "/admin/monitors", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save status codes: got %d, want 303", resp.StatusCode)
	}
	status, saved := s.get(t, s.admin, "/admin/monitors/1")
	if status != http.StatusOK || !strings.Contains(saved, `value="204, 501-503"`) {
		t.Fatalf("edit monitor: got %d, want 200 with the saved status codes", status)
	}
}

func TestHTTPMonitorStatusCodesInTheAPI(t *testing.T) {
	s := newSite(t)
	token := createAPIToken(t, s, "monitors:read", "monitors:create", "monitors:update")
	input := `{"name":"API","target":"https://api.example.test","accepted_status_codes":"401, 500-504"}`
	s.api(t, http.MethodPost, "/monitors", token, input, http.StatusCreated)
	path := "/monitors/1"
	s.api(t, http.MethodPatch, path, token, `{"accepted_status_codes":"2xx"}`, http.StatusUnprocessableEntity)
	s.api(t, http.MethodPatch, path, token, `{"name":"new name"}`, http.StatusNoContent)
	_, body := s.api(t, http.MethodGet, path, token, "", http.StatusOK)
	if !strings.Contains(body, `"accepted_status_codes":"401, 500-504"`) {
		t.Fatal("the status codes did not survive an unrelated patch")
	}

	s.api(t, http.MethodPatch, path, token, `{"kind":"dns","target":"api.example.test"}`, http.StatusNoContent)
	_, body = s.api(t, http.MethodGet, path, token, "", http.StatusOK)
	if !strings.Contains(body, `"accepted_status_codes":""`) {
		t.Fatal("changing to another monitor kind should clear the status codes")
	}
}
