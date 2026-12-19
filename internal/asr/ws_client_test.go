package asr

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"sheng/internal/domain"
	"sheng/internal/wsconn"
)

type testWSFrame struct {
	opcode  byte
	payload []byte
}

func readClientWSFrame(br *bufio.Reader) (testWSFrame, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return testWSFrame{}, err
	}
	op := hdr[0] & 0x0f
	masked := hdr[1]&0x80 != 0
	plen := uint64(hdr[1] & 0x7f)
	switch plen {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return testWSFrame{}, err
		}
		plen = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return testWSFrame{}, err
		}
		plen = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(br, mask[:]); err != nil {
			return testWSFrame{}, err
		}
	}
	payload := make([]byte, int(plen))
	if plen > 0 {
		if _, err := io.ReadFull(br, payload); err != nil {
			return testWSFrame{}, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i&3]
			}
		}
	}
	return testWSFrame{opcode: op, payload: payload}, nil
}

func writeServerWSFrame(w io.Writer, opcode byte, payload []byte) error {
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

func startMockWSServer(t *testing.T, requireToken string, onStream func(conn io.ReadWriteCloser, br *bufio.Reader)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requireToken != "" && r.Header.Get("Authorization") != "Bearer "+requireToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		key := r.Header.Get("Sec-WebSocket-Key")
		if key == "" {
			http.Error(w, "missing key", http.StatusBadRequest)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		resp := "HTTP/1.1 101 Switching Protocols\r\n" +
			"Upgrade: websocket\r\n" +
			"Connection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + wsconn.ComputeAcceptKey(key) + "\r\n\r\n"
		if _, err := io.WriteString(conn, resp); err != nil {
			_ = conn.Close()
			return
		}
		if onStream != nil {
			onStream(conn, rw.Reader)
		} else {
			_ = conn.Close()
		}
	}))
}

func TestWSClientPingAndStreaming(t *testing.T) {
	var (
		mu          sync.Mutex
		sawStart    bool
		sawPong     bool
		binaryBytes int
		pongCh      = make(chan struct{})
		pongOnce    sync.Once
	)

	srv := startMockWSServer(t, "secret-ws-key", func(conn io.ReadWriteCloser, br *bufio.Reader) {
		defer conn.Close()
		// Read start config frame or immediate close (for Ping)
		f, err := readClientWSFrame(br)
		if err != nil || f.opcode == wsconn.OpClose {
			return
		}
		if f.opcode == wsconn.OpText && strings.Contains(string(f.payload), `"type":"start"`) {
			mu.Lock()
			sawStart = true
			mu.Unlock()
		}

		// Send server ping -> expect client pong
		_ = writeServerWSFrame(conn, wsconn.OpPing, []byte("hb"))

		sentEvents := false
		for {
			f, err := readClientWSFrame(br)
			if err != nil {
				return
			}
			switch f.opcode {
			case wsconn.OpPong:
				if string(f.payload) == "hb" {
					mu.Lock()
					sawPong = true
					mu.Unlock()
					pongOnce.Do(func() { close(pongCh) })
				}
			case wsconn.OpBinary:
				mu.Lock()
				binaryBytes += len(f.payload)
				mu.Unlock()
				if !sentEvents {
					sentEvents = true
					_ = writeServerWSFrame(conn, wsconn.OpText, []byte(`{"type":"conversation.item.input_audio_transcription.delta","delta":"Hello "}`))
					_ = writeServerWSFrame(conn, wsconn.OpText, []byte(`{"type":"conversation.item.input_audio_transcription.delta","delta":"team"}`))
					_ = writeServerWSFrame(conn, wsconn.OpText, []byte(`{"mode":"2pass-offline","text":"<|en|><|HAPPY|><|Speech|>Hello team!"}`))
				}
			case wsconn.OpClose:
				return
			}
		}
	})
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	cfg := domain.ASRConfig{
		Provider: domain.ASRProviderSenseVoice,
		Endpoint: wsURL,
		Model:    "iic/SenseVoiceSmall",
		Language: "auto",
		ChunkMs:  40,
	}

	client := NewWSClient(cfg, "secret-ws-key")
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}

	badClient := NewWSClient(cfg, "wrong-key")
	if err := badClient.Ping(context.Background()); err == nil {
		t.Fatalf("expected Ping with wrong key to fail")
	}

	stream, err := client.OpenStream(context.Background(), StreamOptions{Speaker: domain.SpeakerOther})
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}

	pcm := make([]byte, 1280) // 40ms
	if err := stream.SendPCM16(context.Background(), pcm, 40*time.Millisecond, true); err != nil {
		t.Fatalf("SendPCM16: %v", err)
	}

	var got []Event
	timeout := time.After(2 * time.Second)
	for len(got) < 3 {
		select {
		case ev := <-stream.Events():
			got = append(got, ev)
		case <-timeout:
			_ = stream.Close()
			t.Fatalf("timed out waiting for WS events, got %+v", got)
		}
	}

	select {
	case <-pongCh:
	case <-time.After(2 * time.Second):
		_ = stream.Close()
		t.Fatalf("timed out waiting for client pong")
	}

	if err := stream.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	mu.Lock()
	okStart, okPong, nBytes := sawStart, sawPong, binaryBytes
	mu.Unlock()
	if !okStart || !okPong || nBytes != 1280 {
		t.Fatalf("unexpected WS wire behavior: start=%v pong=%v binaryBytes=%d", okStart, okPong, nBytes)
	}
	if got[0].IsFinal || got[0].Text != "Hello" || got[1].IsFinal || got[1].Text != "Hello team" {
		t.Fatalf("unexpected interim events: %+v", got[:2])
	}
	if !got[2].IsFinal || got[2].Text != "Hello team!" || got[2].Language != "en" || got[2].Emotion != "happy" {
		t.Fatalf("unexpected final event: %+v", got[2])
	}
}
