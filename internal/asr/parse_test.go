package asr

import (
	"encoding/binary"
	"testing"

	"sheng/internal/domain"
)

func TestEncodeWAV16kMono(t *testing.T) {
	pcm := make([]byte, 320)
	wav := EncodeWAV16kMono(pcm)
	if len(wav) != 44+len(pcm) {
		t.Fatalf("expected length %d, got %d", 44+len(pcm), len(wav))
	}
	if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		t.Fatalf("invalid RIFF/WAVE header")
	}
	if sr := binary.LittleEndian.Uint32(wav[24:28]); sr != 16000 {
		t.Fatalf("expected 16000 Hz, got %d", sr)
	}
	if ch := binary.LittleEndian.Uint16(wav[22:24]); ch != 1 {
		t.Fatalf("expected 1 channel, got %d", ch)
	}
	if bits := binary.LittleEndian.Uint16(wav[34:36]); bits != 16 {
		t.Fatalf("expected 16 bits, got %d", bits)
	}
	if dataLen := binary.LittleEndian.Uint32(wav[40:44]); dataLen != uint32(len(pcm)) {
		t.Fatalf("expected data len %d, got %d", len(pcm), dataLen)
	}
}

func TestParseSenseVoiceTags(t *testing.T) {
	txt, lang, emo := ParseSenseVoiceTags("<|zh|><|HAPPY|><|Speech|><|withitn|>大家好，今天进展很顺利！")
	if txt != "大家好，今天进展很顺利！" || lang != "zh" || emo != "happy" {
		t.Fatalf("unexpected SenseVoice parse: text=%q lang=%q emo=%q", txt, lang, emo)
	}

	txt, lang, emo = ParseSenseVoiceTags("<|nospeech|><|BGM|>")
	if txt != "" || lang != "" || emo != "" {
		t.Fatalf("expected nospeech empty, got text=%q lang=%q emo=%q", txt, lang, emo)
	}
}

func TestParseQwen3Text(t *testing.T) {
	txt, lang := ParseQwen3Text("language Chinese<asr_text>我们周五前确认接口。")
	if txt != "我们周五前确认接口。" || lang != "zh" {
		t.Fatalf("unexpected Qwen3 parse: text=%q lang=%q", txt, lang)
	}

	txt, lang = ParseQwen3Text("language English<asr_text>Let's review the latency numbers.")
	if txt != "Let's review the latency numbers." || lang != "en" {
		t.Fatalf("unexpected Qwen3 English parse: text=%q lang=%q", txt, lang)
	}
}

func TestParseJSONPayloadVariants(t *testing.T) {
	cases := []struct {
		name         string
		provider     domain.ASRProvider
		body         string
		defaultFinal bool
		wantText     string
		wantLang     string
		wantEmo      string
		wantFinal    bool
		wantDelta    bool
	}{
		{
			name:         "sensevoice fastapi result",
			provider:     domain.ASRProviderSenseVoice,
			body:         `{"result":[{"key":"me-1","text":"<|en|><|NEUTRAL|><|Speech|><|withitn|>Hello team.","clean_text":"Hello team."}]}`,
			defaultFinal: true,
			wantText:     "Hello team.",
			wantLang:     "en",
			wantEmo:      "neutral",
			wantFinal:    true,
		},
		{
			name:         "qwen3 openai json",
			provider:     domain.ASRProviderQwen3ASR,
			body:         `{"text":"language Chinese<asr_text>接口已经部署好了。"}`,
			defaultFinal: true,
			wantText:     "接口已经部署好了。",
			wantLang:     "zh",
			wantFinal:    true,
		},
		{
			name:         "funasr 2pass online",
			provider:     domain.ASRProviderCustomWS,
			body:         `{"mode":"2pass-online","text":"正在测试","is_final":false}`,
			defaultFinal: false,
			wantText:     "正在测试",
			wantFinal:    false,
		},
		{
			name:         "funasr 2pass offline",
			provider:     domain.ASRProviderCustomWS,
			body:         `{"mode":"2pass-offline","text":"正在测试语音识别。"}`,
			defaultFinal: false,
			wantText:     "正在测试语音识别。",
			wantFinal:    true,
		},
		{
			name:         "openai realtime delta",
			provider:     domain.ASRProviderQwen3ASR,
			body:         `{"type":"conversation.item.input_audio_transcription.delta","delta":"Hello "}`,
			defaultFinal: false,
			wantText:     "Hello ",
			wantFinal:    false,
			wantDelta:    true,
		},
		{
			name:         "openai realtime completed",
			provider:     domain.ASRProviderQwen3ASR,
			body:         `{"type":"conversation.item.input_audio_transcription.completed","transcript":"Hello world."}`,
			defaultFinal: false,
			wantText:     "Hello world.",
			wantFinal:    true,
		},
		{
			name:         "cohere openai json with full language name",
			provider:     domain.ASRProviderCohereASR,
			body:         `{"text":"Hello team.","language":"English"}`,
			defaultFinal: true,
			wantText:     "Hello team.",
			wantLang:     "en",
			wantFinal:    true,
		},
		{
			name:         "cohere leaked language tag and japanese normalization",
			provider:     domain.ASRProviderCohereASR,
			body:         `{"text":"<|ja|>おはようございます。","language":"Japanese"}`,
			defaultFinal: true,
			wantText:     "おはようございます。",
			wantLang:     "ja",
			wantFinal:    true,
		},
		{
			name:         "chinese full name normalization",
			provider:     domain.ASRProviderCohereASR,
			body:         `{"text":"测试中文。","language":"Chinese"}`,
			defaultFinal: true,
			wantText:     "测试中文。",
			wantLang:     "zh",
			wantFinal:    true,
		},
		{
			name:         "plain text fallback",
			provider:     domain.ASRProviderOpenAIHTTP,
			body:         "Plain transcript output",
			defaultFinal: true,
			wantText:     "Plain transcript output",
			wantFinal:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseJSONPayload(tc.provider, []byte(tc.body), tc.defaultFinal)
			if err != nil {
				t.Fatalf("ParseJSONPayload error: %v", err)
			}
			if got.Text != tc.wantText || got.Language != tc.wantLang || got.Emotion != tc.wantEmo || got.IsFinal != tc.wantFinal || got.IsDelta != tc.wantDelta {
				t.Fatalf("got %+v, want text=%q lang=%q emo=%q final=%v delta=%v",
					got, tc.wantText, tc.wantLang, tc.wantEmo, tc.wantFinal, tc.wantDelta)
			}
		})
	}

	if _, err := ParseJSONPayload(domain.ASRProviderQwen3ASR, []byte(`{"error":{"message":"invalid token"}}`), true); err == nil {
		t.Fatalf("expected error payload to return error")
	}
}
