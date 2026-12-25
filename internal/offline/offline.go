package offline

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

const (
	ChunkBytes      = 3200 // 100ms @ 16kHz 16-bit mono
	DefaultIdleTime = 300 * time.Second

	DoubaoOfflineLibsBase = "https://github.com/J3n5en/voicekey/releases/download/offline-libs/"
	WeTypeOfflinePackURL  = "https://download.z.weixin.qq.com/publish_words/v1/ime_asr_decoder_model/20260710220526250_ime_asr_decoder_model.apk"
	WeTypeOfflinePackSize = 102_920_639
	WeTypeOfflinePackMD5  = "28386481eb94ff73b28ee3949c0cf690"
)

// Asset describes a downloadable offline engine library or model file.
type Asset struct {
	Name   string
	URL    string
	Size   int64
	SHA256 string
	MD5    string
}

// DoubaoOfflineAssets returns the 4 exact assets from app/src-tauri/src/offline.rs.
func DoubaoOfflineAssets() []Asset {
	return []Asset{
		{
			Name:   "libc++_shared.so",
			URL:    DoubaoOfflineLibsBase + "libc%2B%2B_shared.so",
			Size:   911_696,
			SHA256: "e8373ee43274541efd2d34fe0588d55bf953612e1417ad47cfd2c4bd1aa383d0",
		},
		{
			Name:   "libiesapplogger.so",
			URL:    DoubaoOfflineLibsBase + "libiesapplogger.so",
			Size:   67_616,
			SHA256: "08fc4396d0e80aafd83d646ed875289c5987f68a6b3f0827ba1605d2f12130f2",
		},
		{
			Name:   "libaudioeffect.so",
			URL:    DoubaoOfflineLibsBase + "libaudioeffect.so",
			Size:   7_462_456,
			SHA256: "5303cab48de6ef5db6ace4d54779b0e64f9e2eb6a2600dd41638f6d9b67d110f",
		},
		{
			Name: "model.flute",
			URL:  "https://lf3-effectcdn-tos.byteeffecttos.com/obj/ies.fe.effect/b78e55b937a6f7da432097d2d9dc7214?module=model",
			Size: 185_377_526,
			MD5:  "b78e55b937a6f7da432097d2d9dc7214",
		},
	}
}

// Supported returns true on macOS arm64 (matches offline.rs::SUPPORTED).
func Supported() bool {
	return runtime.GOOS == "darwin" && runtime.GOARCH == "arm64"
}

// DownloadAssets downloads and verifies a set of assets into dir atomically.
func DownloadAssets(ctx context.Context, client *http.Client, dir string, assets []Asset, onProgress func(float64)) error {
	if client == nil {
		client = &http.Client{}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var total, done int64
	for _, a := range assets {
		total += a.Size
		if assetPresent(dir, a) {
			done += a.Size
		}
	}
	for _, a := range assets {
		if assetPresent(dir, a) {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			return fmt.Errorf("download %s failed: HTTP %d", a.Name, resp.StatusCode)
		}
		part := filepath.Join(dir, a.Name+".part")
		f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			_ = resp.Body.Close()
			return err
		}
		shaH := sha256.New()
		md5H := md5.New()
		var written int64
		buf := make([]byte, 32*1024)
		var copyErr error
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if _, werr := f.Write(chunk); werr != nil {
					copyErr = werr
					break
				}
				if a.SHA256 != "" {
					shaH.Write(chunk)
				}
				if a.MD5 != "" {
					md5H.Write(chunk)
				}
				written += int64(n)
				if onProgress != nil && total > 0 {
					onProgress(float64(done+written) / float64(total))
				}
			}
			if rerr != nil {
				if rerr != io.EOF {
					copyErr = rerr
				}
				break
			}
		}
		_ = resp.Body.Close()
		_ = f.Close()
		if copyErr != nil {
			_ = os.Remove(part)
			return copyErr
		}
		if a.SHA256 != "" && hex.EncodeToString(shaH.Sum(nil)) != strings.ToLower(a.SHA256) {
			_ = os.Remove(part)
			return fmt.Errorf("%s sha256 verification failed", a.Name)
		}
		if a.MD5 != "" && hex.EncodeToString(md5H.Sum(nil)) != strings.ToLower(a.MD5) {
			_ = os.Remove(part)
			return fmt.Errorf("%s md5 verification failed", a.Name)
		}
		if err := os.Rename(part, filepath.Join(dir, a.Name)); err != nil {
			_ = os.Remove(part)
			return err
		}
		done += a.Size
	}
	if onProgress != nil {
		onProgress(1.0)
	}
	return nil
}

func assetPresent(dir string, a Asset) bool {
	info, err := os.Stat(filepath.Join(dir, a.Name))
	if err != nil {
		return false
	}
	return a.Size <= 0 || info.Size() == a.Size
}

// VerifyFileHash verifies a file's SHA-256 or MD5 hex digest.
func VerifyFileHash(path, wantSHA256, wantMD5 string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	shaH := sha256.New()
	md5H := md5.New()
	mw := io.MultiWriter(shaH, md5H)
	if _, err := io.Copy(mw, f); err != nil {
		return err
	}
	if wantSHA256 != "" && hex.EncodeToString(shaH.Sum(nil)) != strings.ToLower(wantSHA256) {
		return fmt.Errorf("%s sha256 mismatch", filepath.Base(path))
	}
	if wantMD5 != "" && hex.EncodeToString(md5H.Sum(nil)) != strings.ToLower(wantMD5) {
		return fmt.Errorf("%s md5 mismatch", filepath.Base(path))
	}
	return nil
}

// UnpackWeTypeOffline extracts ime_asr_decoder_model.zip from apkPath and extracts
// all *.xnet files and dict.decoder.utf8.txt into destDir atomically.
func UnpackWeTypeOffline(apkPath, destDir string) error {
	tmp := destDir + ".tmp"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	outer, err := zip.OpenReader(apkPath)
	if err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	defer outer.Close()

	var innerEntry *zip.File
	for _, f := range outer.File {
		if f.Name == "ime_asr_decoder_model.zip" {
			innerEntry = f
			break
		}
	}
	if innerEntry == nil {
		_ = os.RemoveAll(tmp)
		return errors.New("ime_asr_decoder_model.zip not found in apk")
	}
	innerPath := filepath.Join(tmp, "inner.zip")
	if err := copyZipFile(innerEntry, innerPath); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	inner, err := zip.OpenReader(innerPath)
	if err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	foundDict := false
	for _, f := range inner.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name := filepath.Base(f.Name)
		if name == "dict.decoder.utf8.txt" || strings.HasSuffix(name, ".xnet") {
			if err := copyZipFile(f, filepath.Join(tmp, name)); err != nil {
				_ = inner.Close()
				_ = os.RemoveAll(tmp)
				return err
			}
			if name == "dict.decoder.utf8.txt" {
				foundDict = true
			}
		}
	}
	_ = inner.Close()
	_ = os.Remove(innerPath)
	if !foundDict {
		_ = os.RemoveAll(tmp)
		return errors.New("dict.decoder.utf8.txt missing from offline package")
	}
	_ = os.RemoveAll(destDir)
	if err := os.Rename(tmp, destDir); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	return nil
}

func copyZipFile(zf *zip.File, dst string) error {
	r, err := zf.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, r)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	return err
}

// WorkerProvider wraps an external `--offline-worker <model>` JSON-lines subprocess
// as a vktypes.Provider with idle termination after IdleTimeout (default 300s).
type WorkerProvider struct {
	ID          string
	Name        string
	Executable  string
	ModelPath   string
	Args        []string
	IdleTimeout time.Duration

	mu     sync.Mutex
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	gen    uint64
	timer  *time.Timer
}

// NewWorkerProvider creates an offline subprocess provider.
// If args is empty, it defaults to ["--offline-worker", modelPath].
func NewWorkerProvider(id, name, executable, modelPath string, args ...string) *WorkerProvider {
	if id == "" {
		id = "offline"
	}
	if name == "" {
		name = "豆包离线"
	}
	if len(args) == 0 && modelPath != "" {
		args = []string{"--offline-worker", modelPath}
	}
	return &WorkerProvider{
		ID:          id,
		Name:        name,
		Executable:  executable,
		ModelPath:   modelPath,
		Args:        args,
		IdleTimeout: DefaultIdleTime,
	}
}

func (p *WorkerProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      p.ID,
		Name:    p.Name,
		Version: "1.0.0",
		API:     "v1",
		Kind:    "offline",
		Builtin: true,
		Audio: vktypes.AudioSpec{
			Codec:      vktypes.CodecPCM16,
			SampleRate: 16000,
			FrameMS:    20,
		},
		Auth: vktypes.AuthSpec{Type: "none"},
	}
}

func (p *WorkerProvider) Init(cfg map[string]any, _ string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if v, ok := cfg["executable"].(string); ok && v != "" {
		p.Executable = v
	}
	if v, ok := cfg["model_path"].(string); ok && v != "" {
		p.ModelPath = v
	}
	return nil
}

func (p *WorkerProvider) VerifyAuth(_ context.Context, _ string) error { return nil }

func (p *WorkerProvider) Prewarm(_ context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gen++
	if !p.runningUnlocked() {
		if err := p.launchUnlocked(); err != nil {
			return err
		}
	}
	p.scheduleIdleUnlocked(p.gen)
	return nil
}

func (p *WorkerProvider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopUnlocked()
	return nil
}

func (p *WorkerProvider) runningUnlocked() bool {
	return p.cmd != nil && p.cmd.ProcessState == nil
}

func (p *WorkerProvider) launchUnlocked() error {
	exe := p.Executable
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return err
		}
	}
	args := p.Args
	if len(args) == 0 && p.ModelPath != "" {
		args = []string{"--offline-worker", p.ModelPath}
	}
	cmd := exec.Command(exe, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return err
	}
	p.cmd = cmd
	p.stdin = stdin
	p.stdout = bufio.NewReader(stdout)
	return nil
}

func (p *WorkerProvider) stopUnlocked() {
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	if p.stdin != nil {
		_ = p.stdin.Close()
		p.stdin = nil
	}
	if p.cmd != nil {
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		_ = p.cmd.Wait()
		p.cmd = nil
	}
	p.stdout = nil
}

func (p *WorkerProvider) scheduleIdleUnlocked(gen uint64) {
	if p.timer != nil {
		p.timer.Stop()
	}
	d := p.IdleTimeout
	if d <= 0 {
		d = DefaultIdleTime
	}
	p.timer = time.AfterFunc(d, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.gen == gen {
			p.stopUnlocked()
		}
	})
}

type workerRequest struct {
	Op  string `json:"op"`
	B64 string `json:"b64,omitempty"`
}

type workerResponse struct {
	OK    bool   `json:"ok"`
	Text  string `json:"text"`
	Error string `json:"error"`
}

func (p *WorkerProvider) call(op, b64 string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gen++
	if !p.runningUnlocked() {
		if err := p.launchUnlocked(); err != nil {
			return "", err
		}
	}
	reqBytes, err := json.Marshal(workerRequest{Op: op, B64: b64})
	if err != nil {
		return "", err
	}
	if _, err := p.stdin.Write(append(reqBytes, '\n')); err != nil {
		p.stopUnlocked()
		return "", errors.New("offline worker exited unexpectedly")
	}
	line, err := p.stdout.ReadString('\n')
	if err != nil {
		p.stopUnlocked()
		return "", errors.New("offline worker exited unexpectedly")
	}
	var resp workerResponse
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		p.stopUnlocked()
		return "", fmt.Errorf("offline worker invalid json: %w", err)
	}
	p.scheduleIdleUnlocked(p.gen)
	if !resp.OK {
		msg := resp.Error
		if msg == "" {
			msg = "unknown error"
		}
		return "", fmt.Errorf("offline worker error: %s", msg)
	}
	return resp.Text, nil
}

func (p *WorkerProvider) StartSession(_ context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	if _, err := p.call("begin", ""); err != nil {
		return nil, err
	}
	return &workerSession{
		p:         p,
		sessionID: sessionID,
		onEvent:   onEvent,
		start:     time.Now(),
	}, nil
}

type workerSession struct {
	p         *WorkerProvider
	sessionID string
	onEvent   func(vktypes.TranscriptEvent)
	start     time.Time

	mu     sync.Mutex
	pcm    []byte
	last   string
	closed bool
}

func (s *workerSession) PushFrame(_ context.Context, frame vktypes.EncodedFrame) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if len(frame.RawBytes) > 0 {
		s.pcm = append(s.pcm, frame.RawBytes...)
	} else if len(frame.PCM16) > 0 {
		for _, sample := range frame.PCM16 {
			s.pcm = append(s.pcm, byte(sample), byte(sample>>8))
		}
	}
	for len(s.pcm) >= ChunkBytes {
		chunk := s.pcm[:ChunkBytes]
		s.pcm = s.pcm[ChunkBytes:]
		b64 := base64.StdEncoding.EncodeToString(chunk)
		text, err := s.p.call("chunk", b64)
		if err != nil {
			s.emitError(err)
			return err
		}
		if text != "" && text != s.last {
			s.last = text
			s.emit(vktypes.EventPartial, text)
		}
	}
	return nil
}

func (s *workerSession) Finish(_ context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if len(s.pcm) > 0 {
		b64 := base64.StdEncoding.EncodeToString(s.pcm)
		s.pcm = nil
		text, err := s.p.call("chunk", b64)
		if err != nil {
			_, _ = s.p.call("cancel", "")
			s.emitError(err)
			return err
		}
		if text != "" && text != s.last {
			s.last = text
			s.emit(vktypes.EventPartial, text)
		}
	}
	finalText, err := s.p.call("end", "")
	if err != nil {
		_, _ = s.p.call("cancel", "")
		s.emitError(err)
		return err
	}
	if finalText == "" {
		finalText = s.last
	}
	s.emit(vktypes.EventFinal, finalText)
	return nil
}

func (s *workerSession) Cancel() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.pcm = nil
	_, err := s.p.call("cancel", "")
	return err
}

func (s *workerSession) emit(typ vktypes.EventType, text string) {
	if s.onEvent == nil {
		return
	}
	s.onEvent(vktypes.TranscriptEvent{
		ProviderID: s.p.ID,
		SessionID:  s.sessionID,
		Type:       typ,
		Text:       text,
		LatencyMS:  time.Since(s.start).Milliseconds(),
	})
}

func (s *workerSession) emitError(err error) {
	if s.onEvent == nil {
		return
	}
	s.onEvent(vktypes.TranscriptEvent{
		ProviderID: s.p.ID,
		SessionID:  s.sessionID,
		Type:       vktypes.EventError,
		Message:    err.Error(),
		LatencyMS:  time.Since(s.start).Milliseconds(),
	})
}
