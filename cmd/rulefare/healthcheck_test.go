package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHealthcheck(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		delay    time.Duration
		timeout  string
		wantCode int
		wantErr  string
	}{
		{name: "ready", status: http.StatusOK, wantCode: 0},
		{name: "not ready", status: http.StatusServiceUnavailable, wantCode: 1, wantErr: "503 Service Unavailable"},
		{name: "timeout", status: http.StatusOK, delay: 200 * time.Millisecond, timeout: "50ms", wantCode: 1, wantErr: "Client.Timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(tt.delay)
				w.WriteHeader(tt.status)
			}))
			defer server.Close()
			args := []string{"--url", server.URL}
			if tt.timeout != "" {
				args = append(args, "--timeout", tt.timeout)
			}
			var stderr strings.Builder
			code := healthcheck(args, &stderr)
			if code != tt.wantCode {
				t.Fatalf("code %d, want %d (stderr %q)", code, tt.wantCode, stderr.String())
			}
			if !strings.Contains(stderr.String(), tt.wantErr) {
				t.Fatalf("stderr %q, want substring %q", stderr.String(), tt.wantErr)
			}
		})
	}
}

func TestHealthcheckUsage(t *testing.T) {
	for _, args := range [][]string{{"unexpected"}, {"--timeout", "0s"}, {"--unknown"}} {
		var stderr strings.Builder
		if code := healthcheck(args, &stderr); code != 2 {
			t.Fatalf("%v: code %d, want 2", args, code)
		}
		if stderr.Len() == 0 {
			t.Fatalf("%v: expected a diagnostic", args)
		}
	}
}

func TestHealthcheckUnreachable(t *testing.T) {
	var stderr strings.Builder
	if code := healthcheck([]string{"--url", "http://127.0.0.1:1/readyz", "--timeout", "1s"}, &stderr); code != 1 {
		t.Fatalf("code %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "rulefare healthcheck:") {
		t.Fatalf("unexpected stderr %q", stderr.String())
	}
}
