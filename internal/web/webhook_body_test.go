package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestCustomWebhookBodyInTheAdmin(t *testing.T) {
	s := newSite(t)
	type notification struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	delivered := make(chan notification, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var message notification
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		delivered <- message
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()

	form := url.Values{"kind": {"webhook"}, "url": {receiver.URL}, "webhook_body": {`{"body":"{{unknown}}"}`}}
	if resp := s.post(t, s.admin, "/admin/alerts", form, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid template: got %d, want 422", resp.StatusCode)
	}
	form.Set("webhook_body", `{"title":"initial {{monitor}}","body":"{{text}}"}`)
	if resp := s.post(t, s.admin, "/admin/alerts", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add a webhook: got %d, want 303", resp.StatusCode)
	}
	const edit = "/admin/alerts/1/body"
	status, page := s.get(t, s.admin, "/admin/alerts?edit_body=1")
	if status != http.StatusOK || !strings.Contains(page, "initial {{monitor}}") {
		t.Fatalf("edit address: got %d, want 200 with the saved body", status)
	}
	if resp := s.post(t, s.anonymous, edit, form, nil); resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/admin/login" {
		t.Fatalf("anonymous edit: got %d, want redirect to sign-in", resp.StatusCode)
	}
	form.Set("webhook_body", `{"title":"{{monitor}}","body":"{{error}}"}`)
	form.Set("url", "https://previous.example.test/alerts")
	if resp := s.post(t, s.admin, edit, form, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("edit for an old destination: got %d, want 409", resp.StatusCode)
	}
	form.Set("url", receiver.URL)
	if resp := s.post(t, s.admin, edit, form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("edit the webhook: got %d, want 303", resp.StatusCode)
	}
	if resp := s.post(t, s.admin, "/admin/alerts/1/test", nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("test the webhook: got %d, want 200", resp.StatusCode)
	}
	select {
	case got := <-delivered:
		want := notification{Title: "test monitor", Body: "this is a test alert from uppies"}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	default:
		t.Fatal("the test alert did not reach the receiver")
	}
}

func TestWebhookBodyIsWriteOnlyInTheAPI(t *testing.T) {
	s := newSite(t)
	token := createAPIToken(t, s, "alert_channels:read", "alert_channels:create", "alert_channels:update")
	const routes = "/alert-channels"
	const template = `{"body":"custom {{text}}"}`
	input, err := json.Marshal(map[string]string{
		"kind": "webhook", "destination": "https://example.test/alerts", "webhook_body": template,
	})
	if err != nil {
		t.Fatal(err)
	}
	s.api(t, http.MethodPost, routes, token, string(input), http.StatusCreated)
	path := routes + "/1"
	_, body := s.api(t, http.MethodGet, path, token, "", http.StatusOK)
	if strings.Contains(body, "webhook_body") || strings.Contains(body, "custom") {
		t.Fatal("the API read exposed the saved template")
	}
	s.api(t, http.MethodPatch, path, token, `{"webhook_body":"[]"}`, http.StatusUnprocessableEntity)
	channel, err := s.store.AlertChannel(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if channel.WebhookBody != template {
		t.Fatal("the invalid patch changed the saved template")
	}
	s.api(t, http.MethodPatch, path, token, `{"destination":"https://other.example.test/alerts"}`, http.StatusNoContent)
	channel, err = s.store.AlertChannel(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if channel.WebhookBody != "" {
		t.Fatal("retargeting carried a private webhook body to the new destination")
	}
}
