package providers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestBaiduRejectsRawPCMAndZeroFinalRange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/up":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		case "/down":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(baiduPacket(243, nil))
		}
	}))
	defer srv.Close()

	p := NewBaiduProvider(t.TempDir())
	p.BaseURL = srv.URL
	sess, err := p.StartSession(context.Background(), "b-cbr", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Cancel()

	// 640B raw PCM16 pretending to be RawBytes must be rejected.
	if err := sess.PushFrame(context.Background(), vktypes.EncodedFrame{
		RawBytes:   make([]byte, 640),
		FinalRange: 0,
	}); err == nil {
		t.Fatal("expected PushFrame to reject 640B raw PCM16 with FinalRange=0")
	}

	// 80B packet with zero FinalRange must also be rejected.
	if err := sess.PushFrame(context.Background(), vktypes.EncodedFrame{
		RawBytes:   make([]byte, 80),
		FinalRange: 0,
	}); err == nil {
		t.Fatal("expected PushFrame to reject FinalRange=0")
	}

	// Genuine 80B CBR Opus packet with non-zero FinalRange succeeds.
	if err := sess.PushFrame(context.Background(), vktypes.EncodedFrame{
		RawBytes:   make([]byte, 80),
		FinalRange: 0x9ABCDEF0,
	}); err != nil {
		t.Fatalf("expected valid 80B CBR frame to succeed, got %v", err)
	}
}

func TestBaiduHTTPStatusAndIncompleteStreamErrors(t *testing.T) {
	t.Run("downstream_500", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/up" {
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		p := NewBaiduProvider(t.TempDir())
		p.BaseURL = srv.URL
		onEv, getEv := collectEvents()
		sess, err := p.StartSession(context.Background(), "b-down-500", onEv)
		if err != nil {
			t.Fatal(err)
		}
		if err := sess.Finish(context.Background()); err == nil {
			t.Fatal("expected Finish to fail on downstream HTTP 500")
		}
		for _, ev := range getEv() {
			if ev.Type == vktypes.EventFinal {
				t.Fatalf("must not emit EventFinal on downstream HTTP 500: %+v", ev)
			}
		}
	})

	t.Run("upstream_500", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/up" {
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(baiduPacket(243, nil))
		}))
		defer srv.Close()

		p := NewBaiduProvider(t.TempDir())
		p.BaseURL = srv.URL
		onEv, getEv := collectEvents()
		sess, err := p.StartSession(context.Background(), "b-up-502", onEv)
		if err != nil {
			t.Fatal(err)
		}
		if err := sess.Finish(context.Background()); err == nil {
			t.Fatal("expected Finish to fail on upstream HTTP 502")
		}
		for _, ev := range getEv() {
			if ev.Type == vktypes.EventFinal {
				t.Fatalf("must not emit EventFinal on upstream HTTP 502: %+v", ev)
			}
		}
	})

	t.Run("eof_without_terminal_frame", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		p := NewBaiduProvider(t.TempDir())
		p.BaseURL = srv.URL
		onEv, getEv := collectEvents()
		sess, err := p.StartSession(context.Background(), "b-eof", onEv)
		if err != nil {
			t.Fatal(err)
		}
		if err := sess.Finish(context.Background()); err == nil {
			t.Fatal("expected Finish to fail when downstream closes without terminal frame")
		}
		for _, ev := range getEv() {
			if ev.Type == vktypes.EventFinal {
				t.Fatalf("must not emit EventFinal on truncated stream: %+v", ev)
			}
		}
	})

	t.Run("context_timeout", func(t *testing.T) {
		blockCh := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/up" {
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(http.StatusOK)
				return
			}
			<-blockCh
		}))
		defer func() {
			close(blockCh)
			srv.Close()
		}()

		p := NewBaiduProvider(t.TempDir())
		p.BaseURL = srv.URL
		onEv, getEv := collectEvents()
		sess, err := p.StartSession(context.Background(), "b-timeout", onEv)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
		defer cancel()
		if err := sess.Finish(ctx); err == nil {
			t.Fatal("expected Finish to fail on context timeout")
		}
		for _, ev := range getEv() {
			if ev.Type == vktypes.EventFinal {
				t.Fatalf("must not emit EventFinal on context timeout: %+v", ev)
			}
		}
	})
}
