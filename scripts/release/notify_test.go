package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type localTransport func(*http.Request) (*http.Response, error)

func (f localTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestNotifyLocalReceiver(t *testing.T) {
	r := checked(t, samplePlan())
	p := publication{release: r, Assets: map[string]string{r.archive("amd64"): "verified"}}
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.Header.Get("Content-Type") != "application/json" ||
			req.URL.Query().Get("wait") != "true" || req.URL.Query().Get("thread_id") != "42" {
			t.Error("expected a confirmed JSON post in the original thread")
		}
		var body struct {
			Content string
			Allowed struct{ Parse []string } `json:"allowed_mentions"`
			Embeds  []struct {
				Description string
				Color       int
				Footer      struct{ Text string }
			}
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.Allowed.Parse == nil || len(body.Allowed.Parse) != 0 || strings.Contains(body.Content, "@") {
			t.Error("Discord mentions must be disabled")
		}
		if !strings.Contains(body.Content, "v1.2.3") || len(body.Embeds) != 1 ||
			!strings.Contains(body.Embeds[0].Description, "/releases/download/v1.2.3/"+r.archive("amd64")) ||
			!strings.Contains(body.Embeds[0].Description, "/commit/"+r.SHA) || body.Embeds[0].Color != 9568176 {
			t.Error("missing release, commit or verified download")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	address, err := url.Parse(receiver.URL)
	if err != nil {
		t.Fatal(err)
	}
	target := url.URL{Scheme: "https", Host: "discord.com", RawQuery: "thread_id=42"}
	sent := 0
	transport := localTransport(func(req *http.Request) (*http.Response, error) {
		sent++
		local := req.Clone(req.Context())
		local.URL.Host = address.Host
		return receiver.Client().Transport.RoundTrip(local)
	})
	if err := notify(t.Context(), "", p, transport); err != nil || sent != 0 {
		t.Fatal("unset secret should not send")
	}
	if err := notify(t.Context(), target.String(), p, transport); err != nil {
		t.Fatal(err)
	}
	if sent != 1 {
		t.Fatalf("sent %d announcements", sent)
	}
}

func TestNotifyRedactsFailures(t *testing.T) {
	p := publication{release: checked(t, samplePlan())}
	target := url.URL{Scheme: "https", Host: "discord.com", Path: "/private-marker"}
	for _, status := range []int{0, http.StatusTooManyRequests, http.StatusTemporaryRedirect} {
		sent := 0
		transport := localTransport(func(req *http.Request) (*http.Response, error) {
			sent++
			if status == 0 {
				return nil, errors.New(req.URL.String())
			}
			h := http.Header{}
			h.Set("Location", "/elsewhere")
			return &http.Response{StatusCode: status, Header: h, Body: http.NoBody}, nil
		})
		err := notify(t.Context(), target.String(), p, transport)
		if err == nil || strings.Contains(err.Error(), "private-marker") || sent != 1 {
			t.Fatalf("expected one redacted failure for HTTP %d", status)
		}
	}
	never := localTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected connection")
		return nil, errors.New("unexpected connection")
	})
	if err := notify(t.Context(), "invalid private-marker", p, never); err == nil || strings.Contains(err.Error(), "private-marker") {
		t.Fatal("invalid configuration was not redacted")
	}
}

func TestForcedAndNightlyNotices(t *testing.T) {
	for _, forced := range []bool{true, false} {
		p := samplePlan()
		p.Force = forced
		checks := passed(p)
		checks[1].Test = "failure"
		r, err := decide(p, checks)
		if err != nil {
			t.Fatal(err)
		}
		pub := publication{release: r}
		notes := pub.notes("v1.2.2", "", "12")
		payload, err := json.Marshal(pub.announcement())
		if err != nil {
			t.Fatal(err)
		}
		notice := "Back up your database"
		if forced {
			notice = "forced this release"
		}
		if !strings.Contains(notes, "race tests failure") || !strings.Contains(notes, notice) ||
			!strings.Contains(string(payload), notice) || strings.Contains(string(payload), "/download/") {
			t.Fatal("check failure, override or available downloads misrepresented")
		}
		if !forced && !strings.Contains(notes, "/compare/v1.2.2..."+p.SHA) {
			t.Fatal("nightly should compare to pinned SHA")
		}
	}
}
