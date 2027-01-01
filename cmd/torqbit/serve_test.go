package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// freeAddr returns a loopback address with a port nothing listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

func TestServeListenFlag(t *testing.T) {
	t.Setenv("TORQBIT_CONFIG", "")
	t.Setenv("TORQBIT_ADMIN_PASSWORD", "")
	t.Chdir(t.TempDir())
	listen := freeAddr(t)

	ctx, cancel := context.WithCancel(t.Context())
	var stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- cmdServe(ctx, []string{"--demo", "--data-dir", filepath.Join(t.TempDir(), "data"),
			"--listen", listen, "--metrics-listen", freeAddr(t), "--log-level", "error"}, &stderr)
	}()

	url := "http://" + listen + "/api/v1/health"
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case err := <-done:
			t.Fatalf("serve stopped early: %v\n%s", err, stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no answer on %s: %v", url, err)
		}
		time.Sleep(50 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not stop")
	}
}

func TestServeRejectsBadListen(t *testing.T) {
	code, _, stderr := runCLI(t, "serve", "--demo", "--listen", "8081")
	if code != 1 || !strings.Contains(stderr, "--listen") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}
