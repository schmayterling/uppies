package check

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRunHTTPWithRequestHeaders(t *testing.T) {
	const origin = "https://origin.example.test"
	const secret = "test-header-value"
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cf-Access-Client-Secret") != "" || r.Header.Get("Origin") != "" {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer other.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/private", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != origin || r.Header.Get("Cf-Access-Client-Secret") != secret {
			w.WriteHeader(http.StatusForbidden)
		}
	})
	mux.HandleFunc("/same", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/private", http.StatusFound)
	})
	mux.HandleFunc("/other", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	options := HTTPOptions{Headers: `{"origin":"` + origin + `","CF-Access-Client-Secret":"` + secret + `"}`}
	for _, path := range []string{"/private", "/same", "/other"} {
		t.Run(path, func(t *testing.T) {
			got := Run(t.Context(), KindHTTP, server.URL+path, options, time.Second)
			if !got.OK {
				t.Fatalf("check with custom headers: %s", got.Error)
			}
		})
	}
}

func TestParseHTTPHeadersRejectsAmbiguousAndManagedHeaders(t *testing.T) {
	for _, input := range []string{
		`{"Origin":"a","origin":"b"}`,
		`{"Origin":"a","Origin":"b"}`,
		`{"Content-Length":"1"}`,
		`{"Host":"example.test"}`,
		`{"X Bad":"x"}`,
	} {
		t.Run(input, func(t *testing.T) {
			if _, err := ParseHTTPHeaders(input); err == nil {
				t.Fatal("invalid request headers were accepted")
			}
		})
	}
}
