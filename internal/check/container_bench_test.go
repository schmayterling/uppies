package check

import (
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func BenchmarkContainer(b *testing.B) {
	for _, network := range []string{"unix", "tcp"} {
		for _, kb := range []int{8, 128} {
			b.Run(fmt.Sprintf("%s/%dKiB", network, kb), func(b *testing.B) {
				addr := "127.0.0.1:0"
				if network == "unix" {
					addr = filepath.Join(b.TempDir(), "s")
				}
				ln, err := net.Listen(network, addr)
				if err != nil {
					b.Fatal(err)
				}
				b.Setenv("UPPIES_CONTAINER_HOST_BENCH", network+"://"+ln.Addr().String())
				const head = `{"Id":"2ed345","State":{"Status":"running","Running":true,"Paused":false,` +
					`"Health":{"Status":"healthy","Log":[]}},"Config":{"Env":["HOME=/","A=`
				const tail = `"]},"NetworkSettings":{"Networks":{}}}`
				body := []byte(head + strings.Repeat("a", kb*1024-len(head)-len(tail)) + tail)
				var requests, conns atomic.Int64
				server := &http.Server{
					Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						requests.Add(1)
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("Content-Length", strconv.Itoa(len(body)))
						_, _ = w.Write(body)
					}),
					ConnState: func(_ net.Conn, state http.ConnState) {
						if state == http.StateNew {
							conns.Add(1)
						}
					},
				}
				go server.Serve(ln)
				defer server.Close()
				ctx := b.Context()
				b.ReportAllocs()
				for b.Loop() {
					got := Run(ctx, KindContainer, "bench/worker", HTTPOptions{}, 3*time.Second)
					if !got.OK {
						b.Fatal(got.Error)
					}
				}
				if requests.Load() != int64(b.N) {
					b.Fatalf("%d requests for %d checks", requests.Load(), b.N)
				}
				b.ReportMetric(float64(conns.Load())/float64(b.N), "conns/op")
			})
		}
	}
}
