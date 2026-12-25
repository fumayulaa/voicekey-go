package offline

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestMockOfflineWorkerHelper(t *testing.T) {
	if os.Getenv("VK_OFFLINE_HELPER") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	var totalBytes int
	for sc.Scan() {
		var req workerRequest
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		var resp workerResponse
		switch req.Op {
		case "begin":
			totalBytes = 0
			resp = workerResponse{OK: true}
		case "chunk":
			b, err := base64.StdEncoding.DecodeString(req.B64)
			if err != nil {
				resp = workerResponse{OK: false, Error: err.Error()}
			} else {
				totalBytes += len(b)
				resp = workerResponse{OK: true, Text: "partial"}
			}
		case "end":
			if totalBytes > 0 {
				resp = workerResponse{OK: true, Text: "final text"}
			} else {
				resp = workerResponse{OK: false, Error: "empty"}
			}
		case "cancel":
			totalBytes = 0
			resp = workerResponse{OK: true}
		}
		out, _ := json.Marshal(resp)
		_, _ = os.Stdout.Write(append(out, '\n'))
	}
	os.Exit(0)
}

func TestWorkerProviderSession(t *testing.T) {
	t.Setenv("VK_OFFLINE_HELPER", "1")
	p := NewWorkerProvider("offline", "MockOffline", os.Args[0], "dummy.flute", "-test.run=TestMockOfflineWorkerHelper")
	p.IdleTimeout = 500 * time.Millisecond
	defer p.Close()

	var events []vktypes.TranscriptEvent
	sess, err := p.StartSession(context.Background(), "s1", func(ev vktypes.TranscriptEvent) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("StartSession failed: %v", err)
	}
	// Send 6 x 640B = 3840B (> 3200B chunk threshold)
	frame := vktypes.EncodedFrame{RawBytes: make([]byte, 640)}
	for i := 0; i < 6; i++ {
		if err := sess.PushFrame(context.Background(), frame); err != nil {
			t.Fatalf("PushFrame %d failed: %v", i, err)
		}
	}
	if err := sess.Finish(context.Background()); err != nil {
		t.Fatalf("Finish failed: %v", err)
	}
	if len(events) < 2 {
		t.Fatalf("expected partial+final events, got %+v", events)
	}
	last := events[len(events)-1]
	if last.Type != vktypes.EventFinal || last.Text != "final text" {
		t.Fatalf("unexpected final event: %+v", last)
	}
}

func TestDownloadAssetsAndUnpackWeTypeOffline(t *testing.T) {
	payload := []byte("hello-offline-model")
	sha := sha256.Sum256(payload)
	m := md5.Sum(payload)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	assets := []Asset{
		{Name: "lib.so", URL: srv.URL + "/lib.so", Size: int64(len(payload)), SHA256: hex.EncodeToString(sha[:])},
		{Name: "model.flute", URL: srv.URL + "/model.flute", Size: int64(len(payload)), MD5: hex.EncodeToString(m[:])},
	}
	if err := DownloadAssets(context.Background(), srv.Client(), dir, assets, nil); err != nil {
		t.Fatalf("DownloadAssets failed: %v", err)
	}

	// Build nested zip matching ime_asr_decoder_model.apk
	var innerBuf bytes.Buffer
	iz := zip.NewWriter(&innerBuf)
	w1, _ := iz.Create("dict.decoder.utf8.txt")
	_, _ = w1.Write([]byte("你好\n"))
	w2, _ := iz.Create("sub/encoder.xnet")
	_, _ = w2.Write([]byte("xnet-bytes"))
	_ = iz.Close()

	apkPath := filepath.Join(dir, "test.apk")
	af, _ := os.Create(apkPath)
	oz := zip.NewWriter(af)
	iw, _ := oz.Create("ime_asr_decoder_model.zip")
	_, _ = iw.Write(innerBuf.Bytes())
	_ = oz.Close()
	_ = af.Close()

	dest := filepath.Join(dir, "wtoffline")
	if err := UnpackWeTypeOffline(apkPath, dest); err != nil {
		t.Fatalf("UnpackWeTypeOffline failed: %v", err)
	}
	for _, name := range []string{"dict.decoder.utf8.txt", "encoder.xnet"} {
		if _, err := os.Stat(filepath.Join(dest, name)); err != nil {
			t.Fatalf("missing extracted file %s: %v", name, err)
		}
	}
}
