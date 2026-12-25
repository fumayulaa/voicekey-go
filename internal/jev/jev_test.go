package jev

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestEndpointProtocolAndPool(t *testing.T) {
	if got := Endpoint(""); got != OfficialEndpoint {
		t.Fatalf("got %q", got)
	}
	if got := Endpoint("sub.nekopeer.com"); got != "https://sub.nekopeer.com/v1/systemone" {
		t.Fatalf("got %q", got)
	}
	if got := Endpoint("https://x.com/api/v1/"); got != "https://x.com/api/v1/systemone" {
		t.Fatalf("got %q", got)
	}
	if got := Endpoint("https://freejev.org/api/v1/decisions/?k=1"); got != "https://freejev.org/api/v1/decisions?k=1" {
		t.Fatalf("got %q", got)
	}
	if DetectProtocol("https://freejev.org/api/v1/decisions") != ProtocolDecisions {
		t.Fatal("expected ProtocolDecisions")
	}
	if DetectProtocol("https://x/v1/systemone?next=/decisions") != ProtocolSystemOne {
		t.Fatal("expected ProtocolSystemOne")
	}

	pool := ParsePool("# comment\n\n a | key_a | \n b | key_b | https://x/decisions \n bad")
	if len(pool) != 2 {
		t.Fatalf("expected 2 targets, got %d", len(pool))
	}
	if pool[0].Endpoint != OfficialEndpoint || pool[1].Endpoint != "https://x/decisions" {
		t.Fatalf("unexpected pool: %+v", pool)
	}
}

func TestMaskBestAndThresholds(t *testing.T) {
	if got := Mask("apikey_xxxxxxxxxxxx"); got != "apikey_…xxxx" {
		t.Fatalf("got %q", got)
	}
	if got := Mask("123456789012"); got != "****" {
		t.Fatalf("got %q", got)
	}
	resp := map[string]any{
		"answers": map[string]any{
			"pick": map[string]any{
				"probabilities": map[string]any{
					"cand_0": 0.1,
					"cand_1": 0.45,
					"cand_2": 0.45,
				},
			},
		},
	}
	if idx, ok := Best(resp, 3); !ok || idx != 1 {
		t.Fatalf("tie should pick lower index 1, got (%d,%v)", idx, ok)
	}
	for n := 1; n <= 10; n++ {
		if want := (n + 1) / 2; ThresholdCount(n, ThresholdHalf) != want {
			t.Fatalf("half(%d) got %d want %d", n, ThresholdCount(n, ThresholdHalf), want)
		}
		if want := (n*2 + 2) / 3; ThresholdCount(n, ThresholdTwoThirds) != want {
			t.Fatalf("twoThirds(%d) got %d want %d", n, ThresholdCount(n, ThresholdTwoThirds), want)
		}
		if ThresholdCount(n, ThresholdAll) != n {
			t.Fatalf("all(%d) != %d", n, n)
		}
	}
}

func TestPoolFailoverSystemOneAndDecisions(t *testing.T) {
	var hits atomic.Int32
	srv401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"bad key"}`))
	}))
	defer srv401.Close()

	srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`boom`))
	}))
	defer srv500.Close()

	var sawDecisionsRequestID bool
	var sawDecisionsModel bool
	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, sawDecisionsRequestID = body["request_id"]
		_, sawDecisionsModel = body["model"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answers":{"pick":{"probabilities":{"cand_0":0.2,"cand_1":0.8}}}}`))
	}))
	defer srvOK.Close()

	targets := []Target{
		{Alias: "k1", Key: "bad1", Endpoint: srv401.URL + "/v1/systemone"},
		{Alias: "k2", Key: "bad2", Endpoint: srv500.URL + "/v1/systemone"},
		{Alias: "k3", Key: "goodkey_123456789", Endpoint: srvOK.URL + "/decisions"},
	}
	picked, err := PickWith(context.Background(), targets, DefaultModel, []string{"cand A", "cand B"}, 5*time.Second)
	if err != nil {
		t.Fatalf("PickWith failed: %v", err)
	}
	if picked.Index != 1 || picked.Alias != "k3" || hits.Load() != 3 {
		t.Fatalf("unexpected picked=%+v hits=%d", picked, hits.Load())
	}
	if !sawDecisionsRequestID || sawDecisionsModel {
		t.Fatalf("decisions protocol mismatch: request_id=%v model=%v", sawDecisionsRequestID, sawDecisionsModel)
	}
}
