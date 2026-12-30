package check

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestContainerInspect(t *testing.T) {
	const running = `"Status":"running","Running":true`
	for _, tc := range []struct {
		name, state, want string
	}{
		{"no health check", running, ""},
		{"healthy", running + `,"Health":{"Status":"healthy"}`, ""},
		{"starting", running + `,"Health":{"Status":"starting"}`, "container health check is starting"},
		{"unhealthy", running + `,"Health":{"Status":"unhealthy","Log":[{"Output":"private"}]}`, "container is unhealthy"},
		{"unknown health", running + `,"Health":{"Status":"private"}`, "unknown container health"},
		{"paused", running + `,"Paused":true`, "container is paused"},
		{"restarting", running + `,"Restarting":true`, "container is restarting"},
		{"stopped", `"Status":"exited","Running":false`, "container is not running"},
		{"dead", running + `,"Dead":true`, "container is not running"},
		{"missing state", "", "invalid container inspection response"},
		{"invalid JSON", "private", "invalid container inspection response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.RequestURI != "/v1.44/containers/Web_1.test-2/json" {
					t.Errorf("unexpected inspection: %s %s", r.Method, r.RequestURI)
				}
				_, _ = io.WriteString(w, `{"Config":{"Env":["private"]},"State":{`+tc.state+`}}`)
			}))
			defer engine.Close()
			t.Setenv("UPPIES_CONTAINER_HOST_REMOTE", "tcp://"+engine.Listener.Addr().String())
			got := Run(t.Context(), KindContainer, "remote/Web_1.test-2", HTTPOptions{}, time.Second)
			if got.OK != (tc.want == "") || got.Error != tc.want {
				t.Fatalf("got %+v, want error %q", got, tc.want)
			}
		})
	}
}

func TestContainerUnixSocket(t *testing.T) {
	// Keep the path short enough for macOS.
	socket := filepath.Join(t.TempDir(), "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	engine := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != "/v1.44/containers/ab1234/json" {
			t.Errorf("unexpected request: %s", r.RequestURI)
		}
		_, _ = io.WriteString(w, `{"State":{"Status":"running","Running":true}}`)
	})}
	go engine.Serve(listener)
	defer engine.Close()
	t.Setenv("UPPIES_CONTAINER_HOST_LOCAL", "unix://"+socket)
	got := Run(t.Context(), KindContainer, "local/ab1234", HTTPOptions{}, time.Second)
	if !got.OK {
		t.Fatal(got.Error)
	}
}

func TestContainerEngineFailures(t *testing.T) {
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.44/containers/missing/json":
			http.Error(w, "private", http.StatusNotFound)
		case "/v1.44/containers/redirect/json":
			http.Redirect(w, r, "/private", http.StatusFound)
		case "/v1.44/containers/large/json":
			_, _ = io.WriteString(w, `{"State":{"Status":"running","Running":true}}`+strings.Repeat(" ", 4<<20))
		case "/v1.44/containers/slow/json":
			<-r.Context().Done()
		default:
			t.Errorf("unexpected request: %s", r.RequestURI)
		}
	}))
	defer engine.Close()
	t.Setenv("UPPIES_CONTAINER_HOST_REMOTE", engine.URL)
	for name, want := range map[string]string{
		"missing":  "container not found",
		"redirect": "container inspection returned HTTP 302",
		"large":    "invalid container inspection response",
	} {
		got := Run(t.Context(), KindContainer, "remote/"+name, HTTPOptions{}, 3*time.Second)
		if got.OK || got.Error != want {
			t.Errorf("%s: got %+v, want %q", name, got, want)
		}
	}
	got := Run(t.Context(), KindContainer, "remote/slow", HTTPOptions{}, 100*time.Millisecond)
	if got.OK || got.Error != "no answer within 100ms" {
		t.Fatalf("timeout: %+v", got)
	}
}

func TestContainerTarget(t *testing.T) {
	t.Setenv("UPPIES_CONTAINER_HOST_LOCAL", "https://example.test")
	t.Setenv("UPPIES_CONTAINER_HOST_MISSING", "")
	if err := ValidateTarget(KindContainer, "local/web"); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{
		"missing/web", "local", "local/", "local/..", "local/a/b",
		"local/a%2Fb", "local/a?size=1", "unix:///tmp/socket", "local/a\n",
	} {
		if ValidateTarget(KindContainer, target) == nil {
			t.Errorf("accepted %q", target)
		}
	}
	for _, host := range []string{
		"unix://relative", "tcp://host", "tcp://host:99999", "https://host:",
		"https://private@host", "https://host/private", "ftp://host", "http://host?private",
	} {
		t.Setenv("UPPIES_CONTAINER_HOST_LOCAL", host)
		err := ValidateTarget(KindContainer, "local/web")
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("invalid endpoint %q: %v", host, err)
		}
	}
}

func TestContainerReusesConnectionsButRefreshesState(t *testing.T) {
	var connections, requests atomic.Int64
	engine := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			_, _ = io.WriteString(w, `{"State":{"Status":"running","Running":true}}`)
			return
		}
		_, _ = io.WriteString(w, `{"State":{"Status":"exited","Running":false}}`)
	}))
	engine.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	engine.Start()
	defer engine.Close()
	t.Setenv("UPPIES_CONTAINER_HOST_REMOTE", engine.URL)
	for _, want := range []string{"", "container is not running"} {
		got := Run(t.Context(), KindContainer, "remote/web", HTTPOptions{}, time.Second)
		if got.Error != want || got.OK != (want == "") {
			t.Fatalf("got %+v, want error %q", got, want)
		}
	}
	if requests.Load() != 2 || connections.Load() != 1 {
		t.Fatalf("got %d requests on %d connections, want 2 on 1", requests.Load(), connections.Load())
	}
}

func TestContainerUnixSocketsStaySeparate(t *testing.T) {
	dir := t.TempDir()
	for _, host := range []string{"A", "B"} {
		socket := filepath.Join(dir, host)
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		engine := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if host == "B" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = io.WriteString(w, `{"State":{"Status":"running","Running":true}}`)
		})}
		go engine.Serve(listener)
		defer engine.Close()
		t.Setenv("UPPIES_CONTAINER_HOST_"+host, "unix://"+socket)
	}
	for _, tc := range []struct{ target, want string }{
		{"a/app", ""},
		{"b/app", "container not found"},
		{"a/app", ""},
	} {
		got := Run(t.Context(), KindContainer, tc.target, HTTPOptions{}, time.Second)
		if got.Error != tc.want || got.OK != (tc.want == "") {
			t.Fatalf("%s: got %+v, want error %q", tc.target, got, tc.want)
		}
	}
}
