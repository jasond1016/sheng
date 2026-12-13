package asr

import "encoding/binary"

// EncodeWAV16kMono wraps raw 16 kHz mono signed 16-bit PCM bytes in a 44-byte RIFF/WAVE header.
func EncodeWAV16kMono(pcm16 []byte) []byte {
	const (
		sampleRate    = 16000
		channels      = 1
		bitsPerSample = 16
		byteRate      = sampleRate * channels * (bitsPerSample / 8)
		blockAlign    = channels * (bitsPerSample / 8)
	)
	out := make([]byte, 44+len(pcm16))
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(36+len(pcm16)))
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16) // PCM fmt chunk size
	binary.LittleEndian.PutUint16(out[20:22], 1)  // AudioFormat = PCM
	binary.LittleEndian.PutUint16(out[22:24], channels)
	binary.LittleEndian.PutUint32(out[24:28], sampleRate)
	binary.LittleEndian.PutUint32(out[28:32], byteRate)
	binary.LittleEndian.PutUint16(out[32:34], blockAlign)
	binary.LittleEndian.PutUint16(out[34:36], bitsPerSample)
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], uint32(len(pcm16)))
	copy(out[44:], pcm16)
	return out
}
