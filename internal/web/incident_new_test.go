package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func TestTheNewIncidentFormRefusesARepeatedMonitor(t *testing.T) {
	ctx := context.Background()
	s := newSite(t)
	projectID, err := s.store.CreateProject(ctx, "acme", "Acme", 1)
	if err != nil {
		t.Fatal(err)
	}
	monitor := defaultMonitor()
	monitor.Name, monitor.Target = "API", "https://example.test"
	monitorID, err := s.createShown(ctx, projectID, monitor, 1)
	if err != nil {
		t.Fatal(err)
	}
	repeated := strconv.FormatInt(monitorID, 10)
	path := fmt.Sprintf("/admin/status-pages/%d/incidents", projectID)
	form := url.Values{
		"title": {"Test"}, "impact": {"minor"}, "status": {"investigating"}, "message": {"Test"},
		"action": {"draft"}, "monitor": {repeated, repeated},
	}
	resp, err := s.admin.PostForm(s.server.URL+path, form)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err := errors.Join(err, resp.Body.Close()); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "choose monitors from this status page.") {
		t.Fatalf("a repeated monitor: got %d, want 422 with the problem under the monitors", resp.StatusCode)
	}
	incidents, err := s.store.IncidentsByProject(ctx, projectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(incidents) != 0 {
		t.Fatalf("a refused form saved %d incidents, want 0", len(incidents))
	}
}
