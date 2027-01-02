// Package main (mobile/vkcore) exposes VoiceKey's multi-profile, composable
// "plugin-in-plugin" engine as a handle-based native library (C ABI + Android JNI).
//
// Core state management lives in pure Go (core.go) so it is 100% testable under
// standard `CGO_ENABLED=0 go test -race`, while capi.go and jni_android.c provide
// thin zero-dependency C/JNI bindings for Android, iOS, and third-party hosts.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
	"github.com/fumayulaa/voicekey-go/pkg/vkbridge"
	"github.com/fumayulaa/voicekey-go/pkg/vkplugin"
	"github.com/fumayulaa/voicekey-go/pkg/vkprofile"
)

// EventKind constants shared across Go, C ABI, and Android JNI.
const (
	EventKindPartial    int32 = 0
	EventKindFinal      int32 = 1
	EventKindError      int32 = 2
	EventKindCandidates int32 = 3
	EventKindState      int32 = 4
)

// EventCallback receives asynchronous recognition events from a session.
type EventCallback func(sessionHandle int64, kind int32, providerID, text, payloadJSON string)

type managedSession struct {
	handle int64
	sess   vkplugin.Session
	cancel context.CancelFunc
}

// HandleRuntime manages handle-indexed Engines and Sessions safely across FFI boundaries.
type HandleRuntime struct {
	mu         sync.RWMutex
	nextID     atomic.Int64
	engines    map[int64]*vkprofile.Engine
	engineDirs map[int64]string
	bridges    map[int64]*vkbridge.Server
	sessions   map[int64]*managedSession
}

func NewHandleRuntime() *HandleRuntime {
	return &HandleRuntime{
		engines:    make(map[int64]*vkprofile.Engine),
		engineDirs: make(map[int64]string),
		bridges:    make(map[int64]*vkbridge.Server),
		sessions:   make(map[int64]*managedSession),
	}
}

var defaultRuntime = NewHandleRuntime()

func (r *HandleRuntime) CreateEngine(dataDir, profilesJSON string, extraProviders ...vkplugin.Provider) (int64, error) {
	opts := vkprofile.EngineOptions{
		DataDir:        dataDir,
		ExtraProviders: extraProviders,
	}
	if profilesJSON != "" {
		b, err := vkprofile.ParseBundleJSON([]byte(profilesJSON))
		if err != nil {
			return 0, err
		}
		opts.Bundle = &b
	}
	eng, err := vkprofile.NewEngine(opts)
	if err != nil {
		return 0, err
	}
	id := r.nextID.Add(1)
	r.mu.Lock()
	r.engines[id] = eng
	r.engineDirs[id] = dataDir
	r.mu.Unlock()
	return id, nil
}

func (r *HandleRuntime) CloseEngine(handle int64) error {
	r.mu.Lock()
	eng, ok := r.engines[handle]
	br := r.bridges[handle]
	if ok {
		delete(r.engines, handle)
		delete(r.engineDirs, handle)
		delete(r.bridges, handle)
	}
	r.mu.Unlock()
	if br != nil {
		_ = br.Close(context.Background())
	}
	if !ok {
		return nil
	}
	return eng.Close()
}

func (r *HandleRuntime) StartLocalBridge(engineHandle int64, addr, token string) (string, error) {
	r.mu.Lock()
	eng, ok := r.engines[engineHandle]
	dataDir := r.engineDirs[engineHandle]
	existing := r.bridges[engineHandle]
	r.mu.Unlock()
	if !ok || eng == nil {
		return "", fmt.Errorf("vkcore: invalid engine handle %d", engineHandle)
	}
	if existing != nil {
		return existing.Addr(), nil
	}
	srv, err := vkbridge.Start(vkbridge.Config{
		Addr:   addr,
		Token:  token,
		Engine: eng,
		OnPersistBundle: func(raw []byte) {
			if dataDir == "" {
				return
			}
			_ = os.MkdirAll(dataDir, 0o700)
			tmp := filepath.Join(dataDir, "profiles.json.tmp")
			dst := filepath.Join(dataDir, "profiles.json")
			if err := os.WriteFile(tmp, raw, 0o600); err == nil {
				_ = os.Rename(tmp, dst)
			}
		},
	})
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	if prev := r.bridges[engineHandle]; prev != nil {
		r.mu.Unlock()
		_ = srv.Close(context.Background())
		return prev.Addr(), nil
	}
	r.bridges[engineHandle] = srv
	r.mu.Unlock()
	return srv.Addr(), nil
}

func (r *HandleRuntime) StopLocalBridge(engineHandle int64) error {
	r.mu.Lock()
	br := r.bridges[engineHandle]
	delete(r.bridges, engineHandle)
	r.mu.Unlock()
	if br == nil {
		return nil
	}
	return br.Close(context.Background())
}

func (r *HandleRuntime) LocalBridgeStatusJSON(engineHandle int64) string {
	r.mu.RLock()
	br := r.bridges[engineHandle]
	eng := r.engines[engineHandle]
	r.mu.RUnlock()
	if br == nil {
		return `{"running":false}`
	}
	activeProf := ""
	if eng != nil {
		activeProf = eng.ActiveProfileID()
	}
	b, err := json.Marshal(map[string]any{
		"running":         true,
		"addr":            br.Addr(),
		"port":            br.Port(),
		"active_profile":  activeProf,
		"active_sessions": br.ActiveSessions(),
		"idle_gc_runs":    br.IdleGCRuns(),
	})
	if err != nil {
		return `{"running":false}`
	}
	return string(b)
}

func (r *HandleRuntime) getEngine(handle int64) (*vkprofile.Engine, error) {
	r.mu.RLock()
	eng, ok := r.engines[handle]
	r.mu.RUnlock()
	if !ok || eng == nil {
		return nil, fmt.Errorf("vkcore: invalid engine handle %d", handle)
	}
	return eng, nil
}

func (r *HandleRuntime) ApplyProfilesJSON(engineHandle int64, profilesJSON string) error {
	eng, err := r.getEngine(engineHandle)
	if err != nil {
		return err
	}
	return eng.ApplyBundleJSON([]byte(profilesJSON))
}

func (r *HandleRuntime) ListProfilesJSON(engineHandle int64) (string, error) {
	eng, err := r.getEngine(engineHandle)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(eng.ListProfiles())
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (r *HandleRuntime) GetBundleJSON(engineHandle int64) (string, error) {
	eng, err := r.getEngine(engineHandle)
	if err != nil {
		return "", err
	}
	b, err := eng.BundleJSON()
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (r *HandleRuntime) SetActiveProfile(engineHandle int64, profileID string) error {
	eng, err := r.getEngine(engineHandle)
	if err != nil {
		return err
	}
	return eng.SetActiveProfile(profileID)
}

func (r *HandleRuntime) Prewarm(engineHandle int64, profileID string) error {
	eng, err := r.getEngine(engineHandle)
	if err != nil {
		return err
	}
	return eng.Prewarm(context.Background(), profileID)
}

func (r *HandleRuntime) StartSession(engineHandle int64, profileID, sessionID string, cb EventCallback) (int64, error) {
	eng, err := r.getEngine(engineHandle)
	if err != nil {
		return 0, err
	}
	sh := r.nextID.Add(1)
	if sessionID == "" {
		sessionID = fmt.Sprintf("vk-%d", sh)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ctx = vkplugin.WithCandidateObserver(ctx, func(_ string, final bool, cands []vkplugin.CandidateResult) {
		if cb == nil {
			return
		}
		payload, err := json.Marshal(map[string]any{
			"final":      final,
			"candidates": cands,
		})
		if err == nil {
			cb(sh, EventKindCandidates, "", "", string(payload))
		}
	})

	sess, err := eng.StartSession(ctx, profileID, sessionID, func(ev vkplugin.TranscriptEvent) {
		if cb == nil {
			return
		}
		switch ev.Type {
		case vkplugin.EventPartial:
			cb(sh, EventKindPartial, ev.ProviderID, ev.Text, "")
		case vkplugin.EventFinal:
			meta, _ := json.Marshal(map[string]any{
				"latency_ms": ev.LatencyMS,
				"session_id": ev.SessionID,
			})
			cb(sh, EventKindFinal, ev.ProviderID, ev.Text, string(meta))
		case vkplugin.EventError, vkplugin.EventAuthExpired:
			meta, _ := json.Marshal(map[string]any{
				"code":      ev.Code,
				"retryable": ev.Retryable,
				"type":      string(ev.Type),
			})
			cb(sh, EventKindError, ev.ProviderID, ev.Message, string(meta))
		}
	})
	if err != nil {
		cancel()
		return 0, err
	}

	r.mu.Lock()
	r.sessions[sh] = &managedSession{
		handle: sh,
		sess:   sess,
		cancel: cancel,
	}
	r.mu.Unlock()

	if cb != nil {
		cb(sh, EventKindState, "", "recording", "")
	}
	return sh, nil
}

func (r *HandleRuntime) PushPCM16Bytes(sessionHandle int64, pcmBytes []byte) error {
	r.mu.RLock()
	ms, ok := r.sessions[sessionHandle]
	r.mu.RUnlock()
	if !ok || ms == nil {
		return fmt.Errorf("vkcore: invalid session handle %d", sessionHandle)
	}
	if len(pcmBytes) < 2 {
		return nil
	}
	pcm := dsp.PCM16BytesToInt16(pcmBytes)
	return ms.sess.PushFrame(context.Background(), vkplugin.EncodedFrame{PCM16: pcm})
}

func (r *HandleRuntime) FinishSession(sessionHandle int64) error {
	r.mu.Lock()
	ms, ok := r.sessions[sessionHandle]
	if ok {
		delete(r.sessions, sessionHandle)
	}
	r.mu.Unlock()
	if !ok || ms == nil {
		return errors.New("vkcore: session not found")
	}
	defer ms.cancel()
	return ms.sess.Finish(context.Background())
}

func (r *HandleRuntime) CancelSession(sessionHandle int64) error {
	r.mu.Lock()
	ms, ok := r.sessions[sessionHandle]
	if ok {
		delete(r.sessions, sessionHandle)
	}
	r.mu.Unlock()
	if !ok || ms == nil {
		return nil
	}
	defer ms.cancel()
	return ms.sess.Cancel()
}

func main() {}
