package providers

import (
	"testing"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

// TestBaiduManifestAudioComplexity guards against the Baidu Opus encoder
// silently falling back to the default complexity (5). The provider must
// explicitly advertise Complexity: 10 in its Audio manifest.
func TestBaiduManifestAudioComplexity(t *testing.T) {
	p := NewBaiduProvider(t.TempDir())
	m := p.Manifest()

	if got := m.Audio.Complexity; got != 10 {
		t.Fatalf("Baidu Manifest().Audio.Complexity = %d, want 10", got)
	}
	if m.Audio.Codec != vktypes.CodecOpus {
		t.Fatalf("Baidu Manifest().Audio.Codec = %q, want %q", m.Audio.Codec, vktypes.CodecOpus)
	}
	if m.Audio.Bitrate != 32000 {
		t.Fatalf("Baidu Manifest().Audio.Bitrate = %d, want 32000", m.Audio.Bitrate)
	}
}
