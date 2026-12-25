package vktypes

import "context"

type AudioCodec string

const (
	CodecPCM16 AudioCodec = "pcm16"
	CodecOpus  AudioCodec = "opus"
)

type OpusApp string

const (
	OpusAppVoIP  OpusApp = "voip"
	OpusAppAudio OpusApp = "audio"
)

type AudioSpec struct {
	Codec          AudioCodec `json:"codec"`
	SampleRate     int        `json:"sample_rate"`
	Channels       int        `json:"channels,omitempty"`
	FrameMS        int        `json:"frame_ms"`
	OpusApp        OpusApp    `json:"opus_app,omitempty"`
	Bitrate        int        `json:"bitrate,omitempty"`
	Complexity     int        `json:"complexity,omitempty"`
	VBR            bool       `json:"vbr,omitempty"`
	NeedFinalRange bool       `json:"need_final_range,omitempty"`
	LeadSilenceMS  int        `json:"lead_silence_ms,omitempty"`
}

func DefaultSpeechSpec() AudioSpec {
	return AudioSpec{
		Codec:      CodecPCM16,
		SampleRate: 16000,
		Channels:   1,
		FrameMS:    20,
	}
}

func (s AudioSpec) SamplesPerFrame() int {
	sr := s.SampleRate
	if sr <= 0 {
		sr = 16000
	}
	ms := s.FrameMS
	if ms <= 0 {
		ms = 20
	}
	ch := s.Channels
	if ch <= 0 {
		ch = 1
	}
	return sr * ms / 1000 * ch
}

type AuthSpec struct {
	Type            string   `json:"type"` // "none" | "api_key" | "cookie_webview" | "oauth"
	LoginURL        string   `json:"login_url,omitempty"`
	CookieDomain    string   `json:"cookie_domain,omitempty"`
	RequiredCookies []string `json:"required_cookies,omitempty"`
	EnvOverride     string   `json:"env_override,omitempty"`
}

type NetSpec struct {
	AllowedHosts []string `json:"allowed_hosts,omitempty"`
}

type SettingField struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Type     string   `json:"type"` // "text" | "secret" | "number" | "select" | "switch"
	Default  any      `json:"default,omitempty"`
	Options  []string `json:"options,omitempty"`
	Required bool     `json:"required,omitempty"`
	Help     string   `json:"help,omitempty"`
}

type PluginPermission struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Reason string `json:"reason"`
}

type PluginManifest struct {
	ID             string             `json:"id"`
	Name           string             `json:"name"`
	Version        string             `json:"version"`
	API            string             `json:"api"`  // "^1"
	Kind           string             `json:"kind"` // "asr" | "postprocess"
	Author         string             `json:"author,omitempty"`
	Homepage       string             `json:"homepage,omitempty"`
	Website        string             `json:"website,omitempty"`
	Description    string             `json:"description,omitempty"`
	SourceURL      string             `json:"source_url,omitempty"`
	Builtin        bool               `json:"builtin,omitempty"`
	Enabled        bool               `json:"enabled"`
	SHA256         string             `json:"sha256,omitempty"`
	Audio          AudioSpec          `json:"audio"`
	Auth           AuthSpec           `json:"auth"`
	Net            NetSpec            `json:"net"`
	Permissions    []PluginPermission `json:"permissions,omitempty"`
	SettingsSchema []SettingField     `json:"settings_schema,omitempty"`
}

type ChannelInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"` // "builtin", "plugin", "group"
	Description string `json:"description,omitempty"`
	Enabled     bool   `json:"enabled"`
	RequiresKey bool   `json:"requires_key,omitempty"`
	LoggedIn    bool   `json:"logged_in,omitempty"`
}

type EventType string

const (
	EventPartial     EventType = "partial"
	EventFinal       EventType = "final"
	EventError       EventType = "error"
	EventAuthExpired EventType = "auth_expired"
)

type TranscriptEvent struct {
	ProviderID string    `json:"provider_id"`
	SessionID  string    `json:"session_id"`
	Type       EventType `json:"type"`
	Text       string    `json:"text,omitempty"`
	Code       int       `json:"code,omitempty"`
	Retryable  bool      `json:"retryable,omitempty"`
	Message    string    `json:"message,omitempty"`
	LatencyMS  int64     `json:"latency_ms,omitempty"`
}

type EncodedFrame struct {
	Seq        uint32
	PCM16      []int16
	RawBytes   []byte
	FinalRange uint32
	IsLast     bool
}

type Session interface {
	PushFrame(ctx context.Context, frame EncodedFrame) error
	Finish(ctx context.Context) error
	Cancel() error
}

type Provider interface {
	Manifest() PluginManifest
	Init(cfg map[string]any, auth string) error
	Prewarm(ctx context.Context) error
	VerifyAuth(ctx context.Context, auth string) error
	StartSession(ctx context.Context, sessionID string, onEvent func(TranscriptEvent)) (Session, error)
	Close() error
}
