package ipc

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseDeepLink(t *testing.T) {
	sha := strings.Repeat("a", 64)
	spec, err := ParseDeepLink("voicekey://plugin/add?repo=fumayulaa/vk-demo&ref=v1.0.0&sha256=" + sha)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Repo != "fumayulaa/vk-demo" || spec.Ref != "v1.0.0" || spec.SHA256 != sha {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	if _, err := ParseDeepLink("https://evil.com/plugin/add?repo=a/b&sha256=" + sha); err == nil {
		t.Fatal("expected error for non-voicekey scheme")
	}
	if _, err := ParseDeepLink("voicekey://plugin/add?repo=a/b&sha256=short"); err == nil {
		t.Fatal("expected error for invalid sha256")
	}
}

func TestServerClientRoundTripAndPendingCommitDismissMethods(t *testing.T) {
	dir := t.TempDir()
	srv := NewServer(dir)
	pending := "焦点切换待确认文本"

	srv.Register(MethodSessionStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"state": "idle", "pending_confirm": pending != "", "pending_text": pending}, nil
	})
	srv.Register(MethodSessionCommitPending, func(_ context.Context, _ json.RawMessage) (any, error) {
		committed := pending
		pending = ""
		return map[string]any{"committed": committed != "", "text": committed}, nil
	})
	srv.Register(MethodSessionDismissPending, func(_ context.Context, _ json.RawMessage) (any, error) {
		had := pending != ""
		pending = ""
		return map[string]any{"dismissed": had}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	client := NewClient(dir)
	var status map[string]any
	if err := client.Call(ctx, MethodSessionStatus, nil, &status); err != nil {
		t.Fatal(err)
	}
	if status["pending_confirm"] != true || status["pending_text"] != "焦点切换待确认文本" {
		t.Fatalf("unexpected pending status: %+v", status)
	}

	var commitRes map[string]any
	if err := client.Call(ctx, MethodSessionCommitPending, nil, &commitRes); err != nil {
		t.Fatal(err)
	}
	if commitRes["committed"] != true || commitRes["text"] != "焦点切换待确认文本" {
		t.Fatalf("unexpected commit result: %+v", commitRes)
	}

	var dismissRes map[string]any
	if err := client.Call(ctx, MethodSessionDismissPending, nil, &dismissRes); err != nil {
		t.Fatal(err)
	}
	if dismissRes["dismissed"] != false {
		t.Fatalf("expected dismissed=false when already empty, got %+v", dismissRes)
	}
}
