package asr

import (
	"encoding/json"
	"errors"
	"strings"

	"sheng/internal/domain"
)

// ParsedPayload is the normalized transcription result extracted from a server message.
type ParsedPayload struct {
	Text     string
	Language string
	Emotion  string
	IsFinal  bool
	IsDelta  bool
}

var senseVoiceLanguages = map[string]struct{}{
	"zh":       {},
	"en":       {},
	"yue":      {},
	"ja":       {},
	"ko":       {},
	"fr":       {},
	"de":       {},
	"es":       {},
	"it":       {},
	"pt":       {},
	"el":       {},
	"nl":       {},
	"pl":       {},
	"vi":       {},
	"ar":       {},
	"nospeech": {},
}

var senseVoiceEmotions = map[string]struct{}{
	"HAPPY":     {},
	"SAD":       {},
	"ANGRY":     {},
	"NEUTRAL":   {},
	"FEARFUL":   {},
	"DISGUSTED": {},
	"SURPRISED": {},
}

var isoLanguageMap = map[string]string{
	"chinese":    "zh",
	"mandarin":   "zh",
	"zh":         "zh",
	"english":    "en",
	"en":         "en",
	"japanese":   "ja",
	"ja":         "ja",
	"korean":     "ko",
	"ko":         "ko",
	"cantonese":  "yue",
	"yue":        "yue",
	"french":     "fr",
	"fr":         "fr",
	"german":     "de",
	"de":         "de",
	"spanish":    "es",
	"es":         "es",
	"italian":    "it",
	"it":         "it",
	"portuguese": "pt",
	"pt":         "pt",
	"greek":      "el",
	"el":         "el",
	"dutch":      "nl",
	"nl":         "nl",
	"polish":     "pl",
	"pl":         "pl",
	"vietnamese": "vi",
	"vi":         "vi",
	"arabic":     "ar",
	"ar":         "ar",
}

func normalizeISOLang(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" || low == "none" || low == "unknown" {
		return ""
	}
	if mapped, ok := isoLanguageMap[low]; ok {
		return mapped
	}
	return low
}

// ParseSenseVoiceTags extracts language and emotion from SenseVoice `<|...|>` tokens
// and strips all control/event tags from the transcript text.
func ParseSenseVoiceTags(raw string) (text, lang, emotion string) {
	var b strings.Builder
	s := raw
	for {
		start := strings.Index(s, "<|")
		if start < 0 {
			b.WriteString(s)
			break
		}
		b.WriteString(s[:start])
		rest := s[start+2:]
		end := strings.Index(rest, "|>")
		if end < 0 {
			b.WriteString(s[start:])
			break
		}
		tag := strings.TrimSpace(rest[:end])
		lowerTag := strings.ToLower(tag)
		upperTag := strings.ToUpper(tag)
		if _, ok := senseVoiceLanguages[lowerTag]; ok && lang == "" {
			lang = lowerTag
		} else if _, ok := senseVoiceEmotions[upperTag]; ok && emotion == "" {
			emotion = strings.ToLower(upperTag)
		}
		s = rest[end+2:]
	}

	clean := strings.TrimSpace(b.String())
	if lang == "nospeech" && clean == "" {
		return "", "", ""
	}
	if lang == "nospeech" {
		lang = ""
	}
	return clean, lang, emotion
}

// ParseQwen3Text extracts the optional `language <Name><asr_text>` prefix emitted by Qwen3-ASR.
func ParseQwen3Text(raw string) (text, lang string) {
	idx := strings.Index(raw, "<asr_text>")
	if idx < 0 {
		return strings.TrimSpace(raw), ""
	}
	prefix := strings.TrimSpace(raw[:idx])
	clean := strings.TrimSpace(raw[idx+len("<asr_text>"):])

	lower := strings.ToLower(prefix)
	lower = strings.TrimSpace(strings.TrimPrefix(lower, "language"))
	lang = normalizeISOLang(lower)
	return clean, lang
}

type rawASRResponse struct {
	Type       string          `json:"type"`
	Mode       string          `json:"mode"`
	Text       string          `json:"text"`
	Delta      string          `json:"delta"`
	Transcript string          `json:"transcript"`
	CleanText  string          `json:"clean_text"`
	Language   string          `json:"language"`
	Lang       string          `json:"lang"`
	Emotion    string          `json:"emotion"`
	IsFinal    *bool           `json:"is_final"`
	Final      *bool           `json:"final"`
	Detail     string          `json:"detail"`
	Error      json.RawMessage `json:"error"`
	Result     []struct {
		Text      string `json:"text"`
		RawText   string `json:"raw_text"`
		CleanText string `json:"clean_text"`
		Language  string `json:"language"`
		Emotion   string `json:"emotion"`
	} `json:"result"`
}

// ParseJSONPayload normalizes JSON or plain-text ASR responses across SenseVoice Small,
// Qwen3-ASR, FunASR 2pass, OpenAI-compatible HTTP/Realtime, and custom WS servers.
func ParseJSONPayload(provider domain.ASRProvider, body []byte, defaultFinal bool) (ParsedPayload, error) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ParsedPayload{}, nil
	}

	if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
		return normalizeParsedText(provider, trimmed, "", "", defaultFinal, false), nil
	}

	var msg rawASRResponse
	if err := json.Unmarshal([]byte(trimmed), &msg); err != nil {
		return ParsedPayload{}, err
	}

	if errMsg := extractJSONError(msg.Error, msg.Detail); errMsg != "" {
		return ParsedPayload{}, errors.New(errMsg)
	}

	isFinal := defaultFinal
	isDelta := false
	if msg.IsFinal != nil {
		isFinal = *msg.IsFinal
	} else if msg.Final != nil {
		isFinal = *msg.Final
	} else {
		mode := strings.ToLower(strings.TrimSpace(msg.Mode))
		typ := strings.ToLower(strings.TrimSpace(msg.Type))
		switch mode {
		case "2pass-online":
			isFinal = false
		case "2pass-offline":
			isFinal = true
		}
		switch {
		case typ == "partial" || typ == "interim":
			isFinal = false
		case typ == "delta" || strings.HasSuffix(typ, ".delta"):
			isFinal = false
			if msg.Delta != "" {
				isDelta = true
			}
		case typ == "final" || typ == "completed" || strings.HasSuffix(typ, ".completed"):
			isFinal = true
		}
	}

	lang := firstNonEmpty(msg.Language, msg.Lang)
	emotion := strings.ToLower(strings.TrimSpace(msg.Emotion))

	var rawText string
	if len(msg.Result) > 0 {
		parts := make([]string, 0, len(msg.Result))
		for _, item := range msg.Result {
			candidate := firstNonEmpty(item.RawText, item.Text, item.CleanText)
			if candidate != "" {
				parts = append(parts, candidate)
			}
			if lang == "" && item.Language != "" {
				lang = item.Language
			}
			if emotion == "" && item.Emotion != "" {
				emotion = strings.ToLower(strings.TrimSpace(item.Emotion))
			}
		}
		rawText = strings.Join(parts, " ")
	}
	if rawText == "" {
		if isDelta && msg.Delta != "" {
			rawText = msg.Delta
		} else {
			rawText = firstNonEmpty(msg.Transcript, msg.Text, msg.Delta, msg.CleanText)
		}
	}

	return normalizeParsedText(provider, rawText, lang, emotion, isFinal, isDelta), nil
}

func normalizeParsedText(_ domain.ASRProvider, rawText, lang, emotion string, isFinal, isDelta bool) ParsedPayload {
	text := rawText
	if strings.Contains(text, "<|") {
		clean, tagLang, tagEmo := ParseSenseVoiceTags(text)
		text = clean
		if lang == "" {
			lang = tagLang
		}
		if emotion == "" {
			emotion = tagEmo
		}
	}
	if strings.Contains(text, "<asr_text>") {
		clean, qLang := ParseQwen3Text(text)
		text = clean
		if lang == "" {
			lang = qLang
		}
	}
	if !isDelta {
		text = strings.TrimSpace(text)
	}
	lang = normalizeISOLang(lang)
	emotion = strings.ToLower(strings.TrimSpace(emotion))
	return ParsedPayload{
		Text:     text,
		Language: lang,
		Emotion:  emotion,
		IsFinal:  isFinal,
		IsDelta:  isDelta,
	}
}

func extractJSONError(rawErr json.RawMessage, detail string) string {
	if len(rawErr) > 0 && string(rawErr) != "null" {
		var str string
		if json.Unmarshal(rawErr, &str) == nil && strings.TrimSpace(str) != "" {
			return str
		}
		var obj struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(rawErr, &obj) == nil && strings.TrimSpace(obj.Message) != "" {
			return obj.Message
		}
	}
	return strings.TrimSpace(detail)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
