package alert

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"uppies/internal/store"
)

func TestSendRendersWebhookStringsAsJSON(t *testing.T) {
	type message struct {
		Title string            `json:"title"`
		Body  string            `json:"body"`
		Data  []json.RawMessage `json:"data"`
	}
	received := make(chan message, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got message
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received <- got
	}))
	defer server.Close()
	channel := store.AlertChannel{
		Kind: "webhook", URL: server.URL,
		WebhookBody: `{"title":"{{ monitor }}","body":"{{error}}","data":[9007199254740993, "{{down_for_seconds}}"]}`,
	}
	event := Event{Monitor: "api \"edge\"", Error: "first line\n{{project}}\xff", DownFor: 73 * time.Second}
	if err := Send(t.Context(), channel, event, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	var got message
	select {
	case got = <-received:
	default:
		t.Fatal("the webhook did not reach the receiver")
	}
	if got.Title != event.Monitor || got.Body != "first line\n{{project}}\uFFFD" {
		t.Fatalf("got title %q and body %q, want the event strings with invalid UTF-8 replaced", got.Title, got.Body)
	}
	if len(got.Data) != 2 || string(got.Data[0]) != "9007199254740993" || string(got.Data[1]) != `"73"` {
		t.Fatalf("got data %s, want the original number followed by the expanded string", got.Data)
	}
}

func TestCustomWebhookBodyIsNotDeliveredToRedirects(t *testing.T) {
	var redirected atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Add(1)
	}))
	defer other.Close()
	configured := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer configured.Close()

	channel := store.AlertChannel{Kind: "webhook", URL: configured.URL, WebhookBody: `{"body":"{{text}}"}`}
	err := Send(t.Context(), channel, Event{Monitor: "api", Down: true}, time.Millisecond)
	if err == nil || err.Error() != "the channel answered with status 307" || redirected.Load() != 0 {
		t.Fatalf("got %v and %d redirected deliveries, want a 307 failure without forwarding", err, redirected.Load())
	}
}

func TestWebhookBodyValidation(t *testing.T) {
	for _, input := range []string{
		`["{{text}}"]`,
		`{"body":"{{unknown}}"}`,
		`{"body":"{{monitor"}`,
		`{"body":"{{text}}"} {}`,
		`{"body":"{{text}}","body":"duplicate"}`,
		`{"body":"` + strings.Repeat("x", 8192) + `"}`,
	} {
		if err := ValidateWebhookBody(input); err == nil {
			t.Fatalf("accepted the invalid template starting with %.70q", input)
		}
	}
}
