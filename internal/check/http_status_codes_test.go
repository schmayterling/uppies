package check

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRunHTTPWithAcceptedStatusCodes(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/limited", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/limited", http.StatusFound)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	for _, tc := range []struct {
		name, path, codes, keyword, wantError string
	}{
		{"a code at the end of a range is up", "/limited", "204, 425-429", "", ""},
		{"an unlisted code is down", "/limited", "200-299, 425-428", "", "status 429"},
		{"an accepted status still needs the keyword", "/limited", "429", "ready", `keyword "ready" not found in the response`},
		{"an accepted redirect is checked directly", "/redirect", "302", "", ""},
		{"an unlisted redirect still follows its location", "/redirect", "429", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := HTTPOptions{AcceptedStatusCodes: tc.codes, Keyword: tc.keyword}
			got := Run(t.Context(), KindHTTP, server.URL+tc.path, options, time.Second)
			if got.OK != (tc.wantError == "") || got.Error != tc.wantError {
				t.Fatalf("got ok=%v error=%q, want error=%q", got.OK, got.Error, tc.wantError)
			}
		})
	}
}
