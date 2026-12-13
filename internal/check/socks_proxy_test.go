package check

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestRunHTTPThroughSOCKSProxy(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	const host = "monitored-service.invalid"
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				t.Error(err)
			}
			return
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Error(err)
			return
		}
		connect := append([]byte{5, 1, 0, 3, byte(len(host))}, host...)
		connect = append(connect, 0, 80)
		for _, exchange := range []struct {
			want, reply []byte
		}{
			{[]byte{5, 2, 0, 2}, []byte{5, 2}},
			{[]byte("\x01\x05probe\x07fixture"), []byte{1, 0}},
			{connect, []byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 80}},
		} {
			got := make([]byte, len(exchange.want))
			if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, exchange.want) {
				t.Errorf("unexpected SOCKS request (%d bytes), read error: %v", len(got), err)
				return
			}
			if _, err := conn.Write(exchange.reply); err != nil {
				t.Error(err)
				return
			}
		}
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			t.Error(err)
			return
		}
		defer req.Body.Close()
		if req.Host != host || req.URL.Path != "/health" {
			t.Errorf("got host %q path %q, want the monitored endpoint", req.Host, req.URL.Path)
			return
		}
		if _, err := io.WriteString(conn, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n"); err != nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
		<-done
	})

	proxy := url.URL{Scheme: "socks5h", Host: listener.Addr().String(), User: url.UserPassword("probe", "fixture")}
	result := Run(t.Context(), KindHTTP, "http://"+host+"/health", HTTPOptions{SOCKSProxy: proxy.String()}, 3*time.Second)
	if !result.OK {
		t.Fatalf("check through authenticated SOCKS: %s", result.Error)
	}
}
