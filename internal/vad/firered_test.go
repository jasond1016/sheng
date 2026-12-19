package vad

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"sheng/internal/wsconn"
)

type testFrame struct {
	opcode  byte
	payload []byte
}

func readClientFrame(br *bufio.Reader) (testFrame, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return testFrame{}, err
	}
	op := hdr[0] & 0x0f
	masked := hdr[1]&0x80 != 0
	plen := uint64(hdr[1] & 0x7f)
	switch plen {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return testFrame{}, err
		}
		plen = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return testFrame{}, err
		}
		plen = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(br, mask[:]); err != nil {
			return testFrame{}, err
		}
	}
	payload := make([]byte, int(plen))
	if plen > 0 {
		if _, err := io.ReadFull(br, payload); err != nil {
			return testFrame{}, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i&3]
			}
		}
	}
	return testFrame{opcode: op, payload: payload}, nil
}

func writeServerFrame(w io.Writer, opcode byte, payload []byte) error {
	var hdr [10]byte
	hdr[0] = 0x80 | opcode
	n := len(payload)
	hdrLen := 2
	switch {
	case n <= 125:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}
	if _, err := w.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		_, err := w.Write(payload)
		return err
	}
	return nil
}

func TestResolveFireRedEndpoint(t *testing.T) {
	cases := []struct {
		name    string
		vadEP   string
		asrEP   string
		want    string
		wantErr bool
	}{
		{
			name:  "explicit ws endpoint with path",
			vadEP: "ws://127.0.0.1:50001/ws/vad",
			asrEP: "http://127.0.0.1:8001/v1/audio/transcriptions",
			want:  "ws://127.0.0.1:50001/ws/vad",
		},
		{
			name:  "explicit http base endpoint appends /ws/vad",
			vadEP: "http://192.168.1.50:50001",
			want:  "ws://192.168.1.50:50001/ws/vad",
		},
		{
			name:  "explicit https root appends /ws/vad",
			vadEP: "https://asr.example.com/",
			want:  "wss://asr.example.com/ws/vad",
		},
		{
			name:  "derive from SenseVoice ASR endpoint",
			asrEP: "http://127.0.0.1:50000/api/v1/asr",
			want:  "ws://127.0.0.1:50000/ws/vad",
		},
		{
			name:  "derive from Qwen3 ASR endpoint",
			asrEP: "http://192.168.1.10:8000/v1/audio/transcriptions",
			want:  "ws://192.168.1.10:8000/ws/vad",
		},
		{
			name:  "derive from Cohere ASR endpoint",
			asrEP: "https://cohere.internal:8001/v1/audio/transcriptions?mode=clean#frag",
			want:  "wss://cohere.internal:8001/ws/vad",
		},
		{
			name:    "both empty returns error",
			wantErr: true,
		},
		{
			name:    "unsupported scheme returns error",
			vadEP:   "ftp://127.0.0.1:50001/ws/vad",
			wantErr: true,
		},
		{
			name:    "missing host returns error",
			asrEP:   "http:///v1/audio/transcriptions",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveFireRedEndpoint(tc.vadEP, tc.asrEP)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFireRedVADPingStreamAndGracefulDegrade(t *testing.T) {
	var (
		mu          sync.Mutex
		vadEnabled  = true
		dropOnBatch = 0
		gotStart    bool
		gotEnd      bool
		batchCount  int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws/vad" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		enabled := vadEnabled
		mu.Unlock()
		if !enabled {
			http.Error(w, `{"detail":"FireRedVAD disabled"}`, http.StatusServiceUnavailable)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-vad" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		key := r.Header.Get("Sec-WebSocket-Key")
		hj := w.(http.Hijacker)
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()

		resp := "HTTP/1.1 101 Switching Protocols\r\n" +
			"Upgrade: websocket\r\n" +
			"Connection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + wsconn.ComputeAcceptKey(key) + "\r\n\r\n"
		if _, err := io.WriteString(conn, resp); err != nil {
			return
		}

		// Expect start JSON
		f, err := readClientFrame(rw.Reader)
		if err != nil || f.opcode == wsconn.OpClose {
			return
		}
		var startMsg map[string]any
		if f.opcode == wsconn.OpText && json.Unmarshal(f.payload, &startMsg) == nil && startMsg["type"] == "start" {
			mu.Lock()
			gotStart = true
			mu.Unlock()
		}
		_ = writeServerFrame(conn, wsconn.OpText, []byte(`{"type":"ready","backend":"firered-onnx"}`))

		for {
			f, err := readClientFrame(rw.Reader)
			if err != nil {
				return
			}
			switch f.opcode {
			case wsconn.OpBinary:
				mu.Lock()
				batchCount++
				n := batchCount
				dropAt := dropOnBatch
				mu.Unlock()

				if dropAt > 0 && n >= dropAt {
					// Simulate server crash/disconnect mid-stream
					return
				}

				// Batch 1: reject loud BGM (speaking=false despite energySpeaking=true)
				// Batch 2+: detect quiet speech (speaking=true despite energySpeaking=false)
				if n == 1 {
					_ = writeServerFrame(conn, wsconn.OpText, []byte(`{"type":"vad","speaking":false,"prob":0.12}`))
				} else {
					_ = writeServerFrame(conn, wsconn.OpText, []byte(`{"type":"vad","speaking":true,"prob":0.88}`))
				}
			case wsconn.OpText:
				if strings.Contains(string(f.payload), `"end"`) {
					mu.Lock()
					gotEnd = true
					mu.Unlock()
				}
			case wsconn.OpClose:
				return
			}
		}
	}))
	defer srv.Close()

	wsEP, err := ResolveFireRedEndpoint("", srv.URL+"/v1/audio/transcriptions")
	if err != nil {
		t.Fatalf("ResolveFireRedEndpoint: %v", err)
	}
	opts := Options{
		Endpoint:     wsEP,
		APIKey:       "sk-vad",
		Threshold:    0.4,
		FrameTimeout: 500 * time.Millisecond,
	}

	// 1. Ping success
	backend, err := Ping(context.Background(), opts)
	if err != nil || backend != "firered-onnx" {
		t.Fatalf("Ping got (%q, %v), want (firered-onnx, nil)", backend, err)
	}

	// 2. Ping returns 503 error when disabled on server
	mu.Lock()
	vadEnabled = false
	mu.Unlock()
	if _, err := Ping(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("expected 503 error when VAD disabled, got %v", err)
	}

	mu.Lock()
	vadEnabled = true
	gotStart = false
	gotEnd = false
	batchCount = 0
	mu.Unlock()

	// 3. Streaming accumulation (20ms -> 40ms) and override of energySpeaking
	stream, err := OpenStream(context.Background(), opts)
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	if stream.Backend() != "firered-onnx" || stream.Degraded() {
		t.Fatalf("unexpected stream initial state: backend=%q degraded=%v", stream.Backend(), stream.Degraded())
	}

	frame20ms := make([]byte, 640)
	// First 20ms buffers without network roundtrip -> returns last known (false, 0, false)
	sp, prob, deg := stream.Process(context.Background(), frame20ms, true)
	if sp || prob != 0 || deg {
		t.Fatalf("expected buffered 20ms to stay non-speaking without degrade, got sp=%v prob=%v deg=%v", sp, prob, deg)
	}
	// Second 20ms reaches 40ms (1280 bytes) -> server returns speaking=false, prob=0.12 (rejects BGM even though energy=true)
	sp, prob, deg = stream.Process(context.Background(), frame20ms, true)
	if sp || prob < 0.1 || deg {
		t.Fatalf("expected batch 1 to override energySpeaking=true with false (prob=0.12), got sp=%v prob=%v deg=%v", sp, prob, deg)
	}

	// Next 40ms chunk -> server returns speaking=true, prob=0.88 even though energySpeaking=false
	sp, prob, deg = stream.Process(context.Background(), make([]byte, 1280), false)
	if !sp || prob < 0.8 || deg {
		t.Fatalf("expected batch 2 to override energySpeaking=false with true (prob=0.88), got sp=%v prob=%v deg=%v", sp, prob, deg)
	}

	if err := stream.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("second Close should be idempotent: %v", err)
	}
	// Give server goroutine a brief moment to observe the end frame
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	okStart, okEnd := gotStart, gotEnd
	mu.Unlock()
	if !okStart || !okEnd {
		t.Fatalf("expected start and end frames on server, got start=%v end=%v", okStart, okEnd)
	}

	// 4. Mid-stream disconnect gracefully falls back to energySpeaking and marks degraded
	mu.Lock()
	batchCount = 0
	dropOnBatch = 2
	mu.Unlock()

	stream2, err := OpenStream(context.Background(), opts)
	if err != nil {
		t.Fatalf("OpenStream 2: %v", err)
	}
	defer stream2.Close()

	sp, _, deg = stream2.Process(context.Background(), make([]byte, 1280), true)
	if sp || deg {
		t.Fatalf("expected batch 1 non-degraded false, got sp=%v deg=%v", sp, deg)
	}
	sp, _, deg = stream2.Process(context.Background(), make([]byte, 1280), true)
	if !sp || !deg || !stream2.Degraded() {
		t.Fatalf("expected mid-stream drop to degrade and fall back to energySpeaking=true, got sp=%v deg=%v streamDegraded=%v", sp, deg, stream2.Degraded())
	}
	// Subsequent calls immediately return energySpeaking without blocking
	sp, _, deg = stream2.Process(context.Background(), make([]byte, 1280), false)
	if sp || !deg {
		t.Fatalf("expected degraded stream to pass through energySpeaking=false, got sp=%v deg=%v", sp, deg)
	}
}
