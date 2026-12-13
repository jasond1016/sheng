package asr

import (
	"context"
	"testing"
	"time"

	"sheng/internal/domain"
)

func TestMockEngineStreamingAndFinal(t *testing.T) {
	eng := NewMockEngine()
	if err := eng.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	for _, spk := range []domain.Speaker{domain.SpeakerMe, domain.SpeakerOther} {
		stream, err := eng.OpenStream(context.Background(), StreamOptions{Speaker: spk})
		if err != nil {
			t.Fatalf("OpenStream(%s): %v", spk, err)
		}

		chunk := make([]byte, 640) // 20 ms at 16 kHz mono PCM16
		pos := time.Duration(0)
		// Feed ~900 ms of speech -> should emit 2 interim events.
		for range 45 {
			if err := stream.SendPCM16(context.Background(), chunk, pos, true); err != nil {
				t.Fatalf("SendPCM16: %v", err)
			}
			pos += 20 * time.Millisecond
		}
		// Feed silence -> should finalize.
		if err := stream.SendPCM16(context.Background(), chunk, pos, false); err != nil {
			t.Fatalf("SendPCM16 silence: %v", err)
		}
		if err := stream.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		var interims, finals int
		for ev := range stream.Events() {
			if ev.Speaker != spk {
				t.Fatalf("expected speaker %s, got %s", spk, ev.Speaker)
			}
			if ev.IsFinal {
				finals++
				if ev.Text == "" || ev.Translation == "" {
					t.Fatalf("expected non-empty final text and translation: %+v", ev)
				}
			} else {
				interims++
			}
		}
		if interims < 2 || finals != 1 {
			t.Fatalf("speaker %s: expected >=2 interims and 1 final, got interims=%d finals=%d", spk, interims, finals)
		}
	}
}
