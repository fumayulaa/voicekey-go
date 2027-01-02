// Package vkplugin provides VoiceKey's composable, zero-desktop-dependency
// "plugin-in-plugin" (插件套插件) speech pipeline abstractions.
//
// Every composite stage (PipelineProvider, ParallelProvider, FailoverProvider,
// OpenAIHTTPProvider) implements the uniform vktypes.Provider contract so
// plugins can be nested arbitrarily and embedded into desktop, server, CLI,
// or Android/iOS hosts as a single unified speech plugin.
package vkplugin

import (
	"context"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

// Public type aliases re-exported so external Go callers can embed pkg/vkplugin
// without importing internal/vktypes.
type (
	AudioCodec       = vktypes.AudioCodec
	OpusApp          = vktypes.OpusApp
	AudioSpec        = vktypes.AudioSpec
	AuthSpec         = vktypes.AuthSpec
	NetSpec          = vktypes.NetSpec
	SettingField     = vktypes.SettingField
	PluginPermission = vktypes.PluginPermission
	PluginManifest   = vktypes.PluginManifest
	ChannelInfo      = vktypes.ChannelInfo
	EventType        = vktypes.EventType
	TranscriptEvent  = vktypes.TranscriptEvent
	EncodedFrame     = vktypes.EncodedFrame
	Session          = vktypes.Session
	Provider         = vktypes.Provider
)

const (
	CodecPCM16 = vktypes.CodecPCM16
	CodecOpus  = vktypes.CodecOpus

	OpusAppVoIP  = vktypes.OpusAppVoIP
	OpusAppAudio = vktypes.OpusAppAudio

	EventPartial     = vktypes.EventPartial
	EventFinal       = vktypes.EventFinal
	EventError       = vktypes.EventError
	EventAuthExpired = vktypes.EventAuthExpired
)

// DefaultSpeechSpec returns VoiceKey's canonical 16 kHz mono 20 ms PCM16 AudioSpec.
func DefaultSpeechSpec() AudioSpec {
	return vktypes.DefaultSpeechSpec()
}

// AudioProcessor is a per-session stateful PCM16 frame transformer.
// Implementations must handle arbitrary frame lengths and remain safe for
// sequential calls within a session.
type AudioProcessor interface {
	Process(pcm []int16) []int16
	Reset()
}

// AudioPlugin constructs per-session AudioProcessors.
type AudioPlugin interface {
	ID() string
	// SkipForOffline indicates whether this audio transform should be bypassed
	// when the target child provider is a local offline engine (e.g. voiceprint
	// anonymization is only needed for cloud-bound audio).
	SkipForOffline() bool
	NewProcessor() AudioProcessor
}

// TextMeta carries context about a finalized utterance passed to TextPlugins.
type TextMeta struct {
	SessionID  string
	ProviderID string
	ProfileID  string
	LatencyMS  int64
	Candidates []CandidateResult
}

// TextPlugin transforms a finalized transcript (e.g., hotword correction,
// punctuation normalization, or LLM speech polishing).
type TextPlugin interface {
	ID() string
	Process(ctx context.Context, text string, meta TextMeta) (string, error)
}

// CandidateResult records one channel's result inside a ParallelProvider session.
type CandidateResult struct {
	ProviderID string `json:"provider_id"`
	Name       string `json:"name,omitempty"`
	Text       string `json:"text"`
	LatencyMS  int64  `json:"latency_ms"`
	Err        string `json:"err,omitempty"`
	Selected   bool   `json:"selected,omitempty"`
}

// CandidateSelector picks the winning candidate index from finalized multi-channel outputs.
type CandidateSelector interface {
	ID() string
	Select(ctx context.Context, candidates []CandidateResult) (int, error)
}

// candidateObserverKey is an optional context key allowing hosts (such as the
// Android dual-channel quick-switch bar or desktop Pick panel) to observe all
// parallel candidates alongside the standard TranscriptEvent stream.
type candidateObserverKey struct{}

// CandidateObserver receives candidate snapshots during and at the end of a
// ParallelProvider session.
type CandidateObserver func(sessionID string, final bool, candidates []CandidateResult)

// WithCandidateObserver attaches a CandidateObserver to ctx.
func WithCandidateObserver(ctx context.Context, fn CandidateObserver) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, candidateObserverKey{}, fn)
}

func candidateObserverFromContext(ctx context.Context) CandidateObserver {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(candidateObserverKey{}).(CandidateObserver)
	return fn
}

// profileIDContextKey carries the active profile ID into nested TextPlugins.
type profileIDContextKey struct{}

// WithProfileID attaches a profile ID to ctx for downstream plugins/observers.
func WithProfileID(ctx context.Context, profileID string) context.Context {
	if profileID == "" {
		return ctx
	}
	return context.WithValue(ctx, profileIDContextKey{}, profileID)
}

func profileIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(profileIDContextKey{}).(string)
	return s
}
