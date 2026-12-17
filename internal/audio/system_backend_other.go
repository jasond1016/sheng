//go:build !darwin || ios

package audio

import "github.com/egoist/mygo/plugins/audiocapture"

func defaultSystemAudioBackend() audiocapture.Backend {
	return nil
}
