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

func TestServerClientRoundTrip(t *testing.T) {
	dir := t.TempDir()
	srv := NewServer(dir)
	srv.Register(MethodSessionStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]string{"state": "idle"}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	var out map[string]string
	client := NewClient(dir)
	if err := client.Call(ctx, MethodSessionStatus, nil, &out); err != nil {
		t.Fatal(err)
	}
	if out["state"] != "idle" {
		t.Fatalf("expected idle, got %+v", out)
	}
}
