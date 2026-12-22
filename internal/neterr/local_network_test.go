package neterr

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

func TestWrapDialErrorDarwinLocalNetworkHints(t *testing.T) {
	noRoute := errors.New("connect: no route to host")
	opNotPerm := errors.New("connect: operation not permitted")

	cases := []struct {
		name     string
		endpoint string
		err      error
	}{
		{"private ipv4 192.168", "http://192.168.1.10:50000/api/v1/asr", noRoute},
		{"private ipv4 10.x", "http://10.0.0.5:8000", opNotPerm},
		{"private ipv4 172.16", "ws://172.16.2.3:8765/ws/asr", noRoute},
		{"private ipv6 fd00", "http://[fd00::1]:8000", noRoute},
		{"link-local ipv6 fe80", "http://[fe80::1]:8000", opNotPerm},
		{"link-local ipv4 169.254", "http://169.254.1.2:8000", noRoute},
		{"cgnat 100.64", "http://100.64.0.5:8000", noRoute},
		{"dot local hostname", "http://mac-mini.local:50000/api/v1/asr", noRoute},
		{"single label hostname", "http://gpu-box:8000/v1/audio/transcriptions", opNotPerm},
		{
			"multi label domain with private opErr addr",
			"http://asr.corp.example:50000/api/v1/asr",
			&net.OpError{
				Op:   "dial",
				Net:  "tcp",
				Addr: &net.TCPAddr{IP: net.ParseIP("10.10.0.8"), Port: 50000},
				Err:  noRoute,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := wrapDialError("darwin", "无法连接 ASR HTTP 服务", tc.endpoint, tc.err)
			if got == nil {
				t.Fatalf("expected non-nil error")
			}
			msg := got.Error()
			if !strings.Contains(msg, "本地网络") || !strings.Contains(msg, "系统设置") {
				t.Fatalf("expected macOS Local Network guidance, got %q", msg)
			}
			if !errors.Is(got, tc.err) {
				t.Fatalf("expected wrapped error chain to match original error, got %v", got)
			}
		})
	}
}

func TestWrapDialErrorNoHintCases(t *testing.T) {
	if got := WrapDialError("prefix", "http://192.168.1.1", nil); got != nil {
		t.Fatalf("expected nil error when err is nil, got %v", got)
	}

	noRoute := errors.New("connect: no route to host")
	connRefused := errors.New("connect: connection refused")

	cases := []struct {
		name     string
		goos     string
		endpoint string
		err      error
	}{
		{"windows private ip", "windows", "http://192.168.1.10:50000/api/v1/asr", noRoute},
		{"linux private ip", "linux", "http://192.168.1.10:50000/api/v1/asr", noRoute},
		{"darwin loopback ipv4", "darwin", "http://127.0.0.1:50000/api/v1/asr", noRoute},
		{"darwin loopback localhost", "darwin", "http://localhost:50000/api/v1/asr", noRoute},
		{"darwin loopback ipv6", "darwin", "http://[::1]:50000/api/v1/asr", noRoute},
		{"darwin public ip", "darwin", "http://8.8.8.8:80", noRoute},
		{"darwin public domain", "darwin", "https://api.openai.com/v1/audio/transcriptions", noRoute},
		{"darwin private ip conn refused", "darwin", "http://192.168.1.10:50000/api/v1/asr", connRefused},
		{"darwin private ip deadline exceeded", "darwin", "http://192.168.1.10:50000/api/v1/asr", context.DeadlineExceeded},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prefix := "无法连接服务"
			got := wrapDialError(tc.goos, prefix, tc.endpoint, tc.err)
			want := prefix + ": " + tc.err.Error()
			if got.Error() != want {
				t.Fatalf("got %q, want %q", got.Error(), want)
			}
			if !errors.Is(got, tc.err) {
				t.Fatalf("expected errors.Is to match original error, got %v", got)
			}
		})
	}
}
