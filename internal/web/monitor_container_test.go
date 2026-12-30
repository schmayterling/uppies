package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestContainerMonitorFormAndAPI(t *testing.T) {
	t.Setenv("UPPIES_CONTAINER_HOST_LOCAL", "unix:///run/private.sock")
	t.Setenv("UPPIES_CONTAINER_HOST_OTHER", "tcp://private.example:2375")
	s := newSite(t)
	form := url.Values{
		"name": {"worker"}, "kind": {"container"}, "target": {"local/worker"},
		"interval_s": {"60"}, "timeout_s": {"5"}, "retries": {"2"}, "retry_interval_s": {"20"}, "recovery_checks": {"2"},
	}
	resp := s.post(t, s.admin, "/admin/monitors", form, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create container monitor: %d", resp.StatusCode)
	}
	code, page := s.get(t, s.admin, "/admin/monitors/1")
	if code != http.StatusOK || !strings.Contains(page, `value="container" selected`) ||
		!strings.Contains(page, `value="local/worker"`) || strings.Contains(page, "private.sock") {
		t.Fatal("edit form must show the selected container and keep its socket private")
	}
	form.Set("target", "local/../worker")
	if resp := s.post(t, s.admin, "/admin/monitors/1", form, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid container target: %d", resp.StatusCode)
	}

	token := createAPIToken(t, s, monitorsRead, monitorsCreate, monitorsUpdate)
	s.api(t, http.MethodPost, "/monitors", token, `{"kind":"container","name":"db","target":"other/db"}`, http.StatusCreated)
	s.api(t, http.MethodPatch, "/monitors/2", token, `{"target":"unix:///tmp/engine"}`, http.StatusUnprocessableEntity)
	m, err := s.store.Monitor(t.Context(), 2)
	if err != nil || m.Kind != "container" || m.Target != "other/db" {
		t.Fatalf("saved container monitor: %q %q %v", m.Kind, m.Target, err)
	}
	_, body := s.api(t, http.MethodGet, "/monitors/2", token, "", http.StatusOK)
	if !strings.Contains(body, `"kind":"container"`) || strings.Contains(body, "other/db") || strings.Contains(body, "private.example") {
		t.Fatal("the API must return the kind and keep the target and host private")
	}
}
