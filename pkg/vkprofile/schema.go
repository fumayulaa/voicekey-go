// Package vkprofile provides declarative, cross-platform multi-profile voice
// configuration (多配置方案) compiled into nested vkplugin "plugin-in-plugin"
// provider trees with strict validation and cycle detection.
package vkprofile

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
	"github.com/fumayulaa/voicekey-go/internal/jev"
	"github.com/fumayulaa/voicekey-go/pkg/vkplugin"
)

const (
	// CurrentSchemaVersion is the current VoiceKey multi-profile schema version.
	CurrentSchemaVersion = 1
	// MaxNestingDepth prevents pathological recursive plugin trees.
	MaxNestingDepth = 12
)

// Bundle is the portable JSON document shared across desktop (macOS/Windows/Linux)
// and mobile (Android/iOS) clients describing multiple voice profiles and shared presets.
type Bundle struct {
	Version         int                                 `json:"version"`
	ActiveProfile   string                              `json:"activeProfile"`
	SharedHotwords  []vkplugin.HotwordRule              `json:"sharedHotwords,omitempty"`
	OpenAIEndpoints map[string]vkplugin.OpenAIASRConfig `json:"openaiEndpoints,omitempty"`
	Jev             jev.Config                          `json:"jev,omitempty"`
	Profiles        []Profile                           `json:"profiles"`
}

// Profile describes one selectable voice configuration preset.
type Profile struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Tags        []string       `json:"tags,omitempty"`
	Audio       AudioChainSpec `json:"audio,omitempty"`
	ASR         NodeSpec       `json:"asr"`
	Text        TextChainSpec  `json:"text,omitempty"`
}

// AudioChainSpec declaratively configures audio preprocessing plugins.
type AudioChainSpec struct {
	VoicePrivacyMode string  `json:"voicePrivacyMode,omitempty"` // "off" | "standard" | "strong"
	LeadSilenceMS    int     `json:"leadSilenceMs,omitempty"`    // e.g. 120ms for Bluetooth SCO
	GainDB           float64 `json:"gainDb,omitempty"`
}

// TextChainSpec declaratively configures post-ASR text processing plugins.
type TextChainSpec struct {
	UseSharedHotwords  bool                         `json:"useSharedHotwords,omitempty"`
	Hotwords           []vkplugin.HotwordRule       `json:"hotwords,omitempty"`
	StripTrailingPunct bool                         `json:"stripTrailingPunct,omitempty"`
	AddTrailingSpace   bool                         `json:"addTrailingSpace,omitempty"`
	SpaceCJKASCII      bool                         `json:"spaceCjkAscii,omitempty"`
	ApplyToPartial     bool                         `json:"applyToPartial,omitempty"`
	Polish             *vkplugin.OpenAIPolishConfig `json:"polish,omitempty"`
}

// NodeSpec is a recursive AST node representing a single or composite ASR plugin
// (插件套插件):
//   - "provider":    leaf provider registered in Engine (e.g. "doubao", "qwen", "openai:magpie")
//   - "parallel":    concurrent multi-channel fan-out + CandidateSelector
//   - "failover":    ordered/rotating failover with mid-stream audio replay
//   - "pipeline":    nested audio/text middleware wrapping a single Child node
//   - "profile_ref": embeds another Profile by ID as a child plugin (cycle-checked!)
type NodeSpec struct {
	Type           string          `json:"type"`
	ID             string          `json:"id,omitempty"`
	ProviderID     string          `json:"providerId,omitempty"`
	ProfileRef     string          `json:"profileRef,omitempty"`
	Children       []NodeSpec      `json:"children,omitempty"`
	Child          *NodeSpec       `json:"child,omitempty"`
	Selector       string          `json:"selector,omitempty"`       // "primary" | "fastest" | "longest" | "jev"
	PartialMode    string          `json:"partialMode,omitempty"`    // "primary" | "fastest"
	Strategy       string          `json:"strategy,omitempty"`       // "order" | "rotate"
	GraceTimeoutMS int             `json:"graceTimeoutMs,omitempty"`
	FinalTimeoutMS int             `json:"finalTimeoutMs,omitempty"`
	CooldownMS     int             `json:"cooldownMs,omitempty"`
	Audio          *AudioChainSpec `json:"audio,omitempty"`
	Text           *TextChainSpec  `json:"text,omitempty"`
}

// DefaultBundle returns VoiceKey's recommended out-of-the-box multi-profile presets
// tuned for both desktop and Android usage.
func DefaultBundle() Bundle {
	return Bundle{
		Version:       CurrentSchemaVersion,
		ActiveProfile: "privacy_dual",
		Jev:           jev.DefaultConfig(),
		SharedHotwords: []vkplugin.HotwordRule{
			{From: "分析牌", To: "安卓版"},
		},
		Profiles: []Profile{
			{
				ID:          "privacy_dual",
				Name:        "双路隐私主力 (豆包+千问)",
				Description: "McAdams 流式声纹脱敏 + 豆包/千问双路并发互补，失败自动降级微信通道",
				Tags:        []string{"default", "privacy", "dual"},
				Audio: AudioChainSpec{
					VoicePrivacyMode: dsp.VoicePrivacyStandard,
					LeadSilenceMS:    80,
				},
				ASR: NodeSpec{
					Type:     "failover",
					ID:       "failover:dual_main",
					Strategy: "order",
					Children: []NodeSpec{
						{
							Type:           "parallel",
							ID:             "parallel:doubao_qwen",
							Selector:       "primary",
							PartialMode:    "fastest",
							GraceTimeoutMS: 2200,
							Children: []NodeSpec{
								{Type: "provider", ProviderID: "doubao"},
								{Type: "provider", ProviderID: "qwen"},
							},
						},
						{Type: "provider", ProviderID: "wetype"},
					},
				},
				Text: TextChainSpec{
					UseSharedHotwords: true,
					ApplyToPartial:    true,
				},
			},
			{
				ID:          "fast_qwen",
				Name:        "极速单路 (千问流式)",
				Description: "最低首字延迟，适合短句快说与弱网环境",
				Tags:        []string{"fast", "single", "privacy"},
				Audio: AudioChainSpec{
					VoicePrivacyMode: dsp.VoicePrivacyStandard,
					LeadSilenceMS:    60,
				},
				ASR: NodeSpec{
					Type:     "failover",
					Strategy: "order",
					Children: []NodeSpec{
						{Type: "provider", ProviderID: "qwen"},
						{Type: "provider", ProviderID: "doubao"},
					},
				},
				Text: TextChainSpec{
					UseSharedHotwords: true,
					ApplyToPartial:    true,
				},
			},
			{
				ID:          "high_privacy_strong",
				Name:        "强声纹脱敏 (豆包+千问)",
				Description: "强档 WSOLA+McAdams 声纹变换，适合高隐私敏感语音输入",
				Tags:        []string{"privacy", "strong"},
				Audio: AudioChainSpec{
					VoicePrivacyMode: dsp.VoicePrivacyStrong,
					LeadSilenceMS:    80,
				},
				ASR: NodeSpec{
					Type:        "parallel",
					Selector:    "primary",
					PartialMode: "fastest",
					Children: []NodeSpec{
						{Type: "provider", ProviderID: "doubao"},
						{Type: "provider", ProviderID: "qwen"},
					},
				},
				Text: TextChainSpec{
					UseSharedHotwords: true,
				},
			},
			{
				ID:          "polish_dual",
				Name:        "长段口述润色 (嵌套双路+LLM)",
				Description: "复用双路隐私主力并外挂口语去噪/中英空格后处理（未配 LLM 时自动无损回退）",
				Tags:        []string{"polish", "nested"},
				ASR: NodeSpec{
					Type:       "profile_ref",
					ProfileRef: "privacy_dual",
				},
				Text: TextChainSpec{
					UseSharedHotwords: true,
					SpaceCJKASCII:     true,
				},
			},
		},
	}
}

// ParseBundleJSON unmarshals, normalizes, and validates a ProfileBundle JSON payload.
func ParseBundleJSON(raw []byte) (Bundle, error) {
	var b Bundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return Bundle{}, fmt.Errorf("vkprofile: parse bundle JSON: %w", err)
	}
	b.Normalize()
	if err := b.Validate(); err != nil {
		return Bundle{}, err
	}
	return b, nil
}

// Normalize fills default schema version, active profile, and privacy mode values.
func (b *Bundle) Normalize() {
	if b.Version <= 0 {
		b.Version = CurrentSchemaVersion
	}
	b.Jev.SanitizeSelection()
	for i := range b.Profiles {
		p := &b.Profiles[i]
		p.ID = strings.TrimSpace(p.ID)
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" {
			p.Name = p.ID
		}
		if strings.TrimSpace(p.Audio.VoicePrivacyMode) != "" {
			p.Audio.VoicePrivacyMode = dsp.NormalizeVoicePrivacyMode(p.Audio.VoicePrivacyMode)
		}
	}
	if strings.TrimSpace(b.ActiveProfile) == "" && len(b.Profiles) > 0 {
		b.ActiveProfile = b.Profiles[0].ID
	}
}

// Validate checks structural integrity, node types, nesting depth, and profile_ref cycles.
func (b *Bundle) Validate() error {
	if len(b.Profiles) == 0 {
		return errors.New("vkprofile: bundle must define at least one profile")
	}
	byID := make(map[string]*Profile, len(b.Profiles))
	for i := range b.Profiles {
		p := &b.Profiles[i]
		if p.ID == "" {
			return fmt.Errorf("vkprofile: profiles[%d] has empty id", i)
		}
		if _, dup := byID[p.ID]; dup {
			return fmt.Errorf("vkprofile: duplicate profile id %q", p.ID)
		}
		byID[p.ID] = p
	}
	if b.ActiveProfile != "" {
		if _, ok := byID[b.ActiveProfile]; !ok {
			return fmt.Errorf("vkprofile: activeProfile %q not found in profiles", b.ActiveProfile)
		}
	}
	for i := range b.Profiles {
		p := &b.Profiles[i]
		visited := map[string]bool{p.ID: true}
		if err := validateNode(&p.ASR, byID, visited, 0); err != nil {
			return fmt.Errorf("vkprofile: profile %q: %w", p.ID, err)
		}
	}
	return nil
}

func validateNode(n *NodeSpec, byID map[string]*Profile, visited map[string]bool, depth int) error {
	if n == nil {
		return errors.New("nil node")
	}
	if depth > MaxNestingDepth {
		return fmt.Errorf("nesting depth exceeds max (%d)", MaxNestingDepth)
	}
	switch strings.ToLower(strings.TrimSpace(n.Type)) {
	case "provider":
		if strings.TrimSpace(n.ProviderID) == "" {
			return errors.New("provider node requires non-empty providerId")
		}
		return nil
	case "parallel", "failover":
		if len(n.Children) == 0 {
			return fmt.Errorf("%s node requires at least 1 child", n.Type)
		}
		for i := range n.Children {
			if err := validateNode(&n.Children[i], byID, visited, depth+1); err != nil {
				return fmt.Errorf("%s.children[%d]: %w", n.Type, i, err)
			}
		}
		return nil
	case "pipeline":
		if n.Child == nil {
			return errors.New("pipeline node requires non-nil child")
		}
		return validateNode(n.Child, byID, visited, depth+1)
	case "profile_ref":
		ref := strings.TrimSpace(n.ProfileRef)
		if ref == "" {
			return errors.New("profile_ref node requires non-empty profileRef")
		}
		target, ok := byID[ref]
		if !ok {
			return fmt.Errorf("profile_ref %q not found", ref)
		}
		if visited[ref] {
			return fmt.Errorf("cyclic profile_ref detected involving %q", ref)
		}
		nextVisited := make(map[string]bool, len(visited)+1)
		for k, v := range visited {
			nextVisited[k] = v
		}
		nextVisited[ref] = true
		return validateNode(&target.ASR, byID, nextVisited, depth+1)
	default:
		return fmt.Errorf("unknown node type %q", n.Type)
	}
}
