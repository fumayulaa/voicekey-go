package providers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

	if err := sess.PushFrame(context.Background(), vktypes.EncodedFrame{
		RawBytes:   make([]byte, 640),
		FinalRange: 0,
	}); err == nil {
		t.Fatal("expected PushFrame to reject 640B raw PCM16 with FinalRange=0")
	}

	if err := sess.PushFrame(context.Background(), vktypes.EncodedFrame{
		RawBytes:   make([]byte, 80),
		FinalRange: 0,
	}); err == nil {
		t.Fatal("expected PushFrame to reject FinalRange=0")
	}

	if err := sess.PushFrame(context.Background(), vktypes.EncodedFrame{
		RawBytes:   make([]byte, 80),
		FinalRange: 0x9ABCDEF0,
	}); err != nil {
		t.Fatalf("expected valid 80B CBR frame to succeed, got %v", err)
	}
}

func TestBaiduBlockedPipeCancelDoesNotDeadlock(t *testing.T) {
	unblockServer := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Intentionally do NOT read r.Body so io.Pipe / chunked upload stalls!
		<-unblockServer
	}))
	defer func() {
		close(unblockServer)
		srv.Close()
	}()

	p := NewBaiduProvider(t.TempDir())
	p.BaseURL = srv.URL
	sess, err := p.StartSession(context.Background(), "b-stall", nil)
	if err != nil {
		t.Fatal(err)
	}

	pushDone := make(chan error, 1)
	go func() {
		// Push enough 8-frame batches to fill HTTP/pipe buffers and block pw.Write.
		for i := 0; i < 512; i++ {
			if err := sess.PushFrame(context.Background(), vktypes.EncodedFrame{
				RawBytes:   make([]byte, 80),
				FinalRange: 0x11223344,
			}); err != nil {
				pushDone <- err
				return
			}
		}
		pushDone <- sess.Finish(context.Background())
	}()

	time.Sleep(40 * time.Millisecond)

	cancelDone := make(chan error, 1)
	go func() {
		cancelDone <- sess.Cancel()
	}()

	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatalf("Cancel() returned unexpected error: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Cancel() deadlocked while PushFrame/pw.Write was blocked")
	}

	select {
	case <-pushDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("blocked PushFrame/Finish goroutine did not unblock after Cancel()")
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
		sess, startErr := p.StartSession(context.Background(), "b-down-500", onEv)
		var finalErr error
		if startErr != nil {
			// Fast downstream HTTP 500 can close the upload pipe before StartSession finishes writing startPkt.
			finalErr = startErr
		} else {
			finalErr = sess.Finish(context.Background())
		}
		if finalErr == nil {
			t.Fatal("expected StartSession or Finish to fail on downstream HTTP 500")
		}
		if !strings.Contains(finalErr.Error(), "500") {
			t.Fatalf("expected downstream HTTP 500 error, got: %v", finalErr)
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
