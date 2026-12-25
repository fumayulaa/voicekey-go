package providers

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/fumayulaa/voicekey-go/internal/pb"
	"github.com/fumayulaa/voicekey-go/internal/providers/chatterfly"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func httpToWS(u string) string {
	return "ws" + strings.TrimPrefix(u, "http")
}

func collectEvents() (func(vktypes.TranscriptEvent), func() []vktypes.TranscriptEvent) {
	var mu sync.Mutex
	var out []vktypes.TranscriptEvent
	return func(ev vktypes.TranscriptEvent) {
			mu.Lock()
			out = append(out, ev)
			mu.Unlock()
		}, func() []vktypes.TranscriptEvent {
			mu.Lock()
			defer mu.Unlock()
			cp := make([]vktypes.TranscriptEvent, len(out))
			copy(cp, out)
			return cp
		}
}

func lastFinal(t *testing.T, events []vktypes.TranscriptEvent) string {
	t.Helper()
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == vktypes.EventFinal {
			return events[i].Text
		}
	}
	t.Fatalf("no final event in %+v", events)
	return ""
}

func TestAllBuiltinProvidersCount(t *testing.T) {
	all := AllBuiltinProviders(t.TempDir())
	if len(all) != 9 {
		t.Fatalf("expected 9 builtin cloud providers, got %d", len(all))
	}
	seen := map[string]bool{}
	for _, p := range all {
		m := p.Manifest()
		if m.ID == "" || seen[m.ID] {
			t.Fatalf("duplicate or empty provider ID: %q", m.ID)
		}
		seen[m.ID] = true
	}
}

func TestSecp128r1ECDHAndSnappyRoundTrip(t *testing.T) {
	kA, pubA := secp128r1Keypair()
	kB, pubB := secp128r1Keypair()
	sA, err := secp128r1SharedX(kA, pubB)
	if err != nil {
		t.Fatal(err)
	}
	sB, err := secp128r1SharedX(kB, pubA)
	if err != nil {
		t.Fatal(err)
	}
	if len(sA) != 32 || sA != sB {
		t.Fatalf("ECDH shared secret mismatch: %q vs %q", sA, sB)
	}
	// Multi-chunk Snappy round trip (>60 bytes)
	raw := []byte(strings.Repeat("voicekey-wetype-snappy-test-", 8))
	comp := SnappyCompress(raw)
	dec, err := SnappyDecompress(comp)
	if err != nil {
		t.Fatalf("SnappyDecompress failed: %v", err)
	}
	if string(dec) != string(raw) {
		t.Fatalf("snappy roundtrip mismatch")
	}
}

func TestDoubaoProviderMockAndReplay(t *testing.T) {
	dir := t.TempDir()
	var regCalls atomic.Int32
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := regCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"device_id_str": "did_" + string(rune('0'+n))})
	}))
	defer regSrv.Close()

	var wsConns atomic.Int32
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connIdx := wsConns.Add(1)
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			f, err := pb.Parse(data)
			if err != nil {
				return
			}
			method, _ := f.String(5)
			switch method {
			case "StartTask":
				_ = conn.Write(ctx, websocket.MessageBinary, pb.New().S(4, "TaskStarted").V(5, doubaoOKStatus).Bytes())
			case "StartSession":
				_ = conn.Write(ctx, websocket.MessageBinary, pb.New().S(4, "SessionStarted").V(5, doubaoOKStatus).Bytes())
			case "FinishSession":
				if connIdx == 1 {
					_ = conn.Write(ctx, websocket.MessageBinary, pb.New().S(4, "SessionFailed").V(5, 45000000).S(6, "service discovery failure").Bytes())
					return
				}
				res := `{"results":[{"text":"第一句","index":0,"is_interim":false,"is_vad_finished":true},{"text":"第二句","index":1,"is_interim":true}]}`
				_ = conn.Write(ctx, websocket.MessageBinary, pb.New().S(4, "ASRInfo").V(5, doubaoOKStatus).S(7, res).Bytes())
				_ = conn.Write(ctx, websocket.MessageBinary, pb.New().S(4, "SessionFinished").V(5, doubaoOKStatus).Bytes())
				return
			}
		}
	}))
	defer wsSrv.Close()

	p := NewDoubaoProvider(dir)
	p.DeviceRegURL = regSrv.URL
	p.WSURL = httpToWS(wsSrv.URL)

	onEv, getEv := collectEvents()
	sess, err := p.StartSession(context.Background(), "d1", onEv)
	if err != nil {
		t.Fatalf("StartSession failed: %v", err)
	}
	if err := sess.PushFrame(context.Background(), vktypes.EncodedFrame{RawBytes: []byte{1, 2, 3}}); err != nil {
		t.Fatal(err)
	}
	if err := sess.Finish(context.Background()); err != nil {
		t.Fatalf("Finish failed: %v", err)
	}
	if got := lastFinal(t, getEv()); got != "第一句第二句" {
		t.Fatalf("got %q, want %q", got, "第一句第二句")
	}
	if wsConns.Load() != 2 || regCalls.Load() != 2 {
		t.Fatalf("expected replay with new device: wsConns=%d regCalls=%d", wsConns.Load(), regCalls.Load())
	}
}

func TestWeTypeProviderMock(t *testing.T) {
	dir := t.TempDir()
	serverK, serverPub := secp128r1Keypair()

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"wxws_pb"}})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		var sharedKey []byte
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			top, _ := pb.Parse(data)
			httpPB, _, _ := top.Message(5)
			path, _ := httpPB.String(3)
			body, _ := httpPB.Bytes(6)
			var respBody []byte
			var comp string
			switch path {
			case "/timestamp":
				respBody = nil
			case "/oauth_pubkey_v2":
				plain, _ := aes256ECBDecrypt(wetypeBootKey, body)
				reqF, _ := pb.Parse(plain)
				clientPub, _ := reqF.String(1)
				sx, _ := secp128r1SharedX(serverK, clientPub)
				sharedKey = []byte(sx)
				respPlain := pb.New().S(2, serverPub).S(4, "tok123").Bytes()
				respBody, _ = aes256ECBEncrypt(wetypeBootKey, respPlain)
			case "/gen_uin_v2":
				respPlain := pb.New().V(2, 987654).Bytes()
				respBody, _ = aes256ECBEncrypt(sharedKey, respPlain)
			case "/api_v2":
				if len(body) > 0 {
					plain, _ := aes256ECBDecrypt(sharedKey, body)
					if dec, err := SnappyDecompress(plain); err == nil {
						outer, _ := pb.Parse(dec)
						if inner, ok := outer.Bytes(1); ok {
							inF, _ := pb.Parse(inner)
							seq, _ := inF.Varint(7)
							if seq == 0 {
								// Polished poll response
								respInner := pb.New().S(4, "微信").S(14, "微信输入法。")
								respOuter := pb.New().M(1, respInner).Bytes()
								respBody, _ = aes256ECBEncrypt(sharedKey, SnappyCompress(respOuter))
								comp = "2"
							} else {
								respInner := pb.New().S(4, "微信")
								respOuter := pb.New().M(1, respInner).Bytes()
								respBody, _ = aes256ECBEncrypt(sharedKey, respOuter)
							}
						}
					}
				}
			}
			innerResp := pb.New().V(2, 200)
			if comp != "" {
				innerResp.KV(3, "Kb-CompressionType", comp)
			}
			innerResp.B(5, respBody)
			frame := pb.New().M(4, innerResp).Bytes()
			_ = conn.Write(ctx, websocket.MessageBinary, frame)
		}
	}))
	defer wsSrv.Close()

	p := NewWeTypeProvider(dir)
	p.WSURL = httpToWS(wsSrv.URL)
	p.PollInterval = 10 * time.Millisecond
	defer p.Close()

	onEv, getEv := collectEvents()
	sess, err := p.StartSession(context.Background(), "w1", onEv)
	if err != nil {
		t.Fatalf("StartSession failed: %v", err)
	}
	for i := 0; i < 6; i++ {
		if err := sess.PushFrame(context.Background(), vktypes.EncodedFrame{RawBytes: []byte{0xaa, 0xbb}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := sess.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lastFinal(t, getEv()); got != "微信输入法。" {
		t.Fatalf("got %q, want %q", got, "微信输入法。")
	}
}

func TestQwenProviderMock(t *testing.T) {
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			f, err := pb.Parse(data)
			if err != nil {
				return
			}
			route, _ := f.String(1)
			switch route {
			case "/voice_assistant/channel/attach":
				_ = conn.Write(ctx, websocket.MessageText, []byte(`{"route":"/voice_assistant/channel/attach","data":{"sessionId":"sid1","roundId":"ro_1"}}`))
			case "/voice_assistant/channel/asr/send":
				_ = conn.Write(ctx, websocket.MessageText, []byte(`{"data":{"content":{"text":"千问测试"}}}`))
			case "/voice_assistant/channel/asr/complete":
				_ = conn.Write(ctx, websocket.MessageText, []byte(`{"data":{"sessionId":"sid1","newRoundId":"ro_2","content":{"text":"千问测试完成"}}}`))
			}
		}
	}))
	defer wsSrv.Close()

	p := NewQwenProvider(t.TempDir())
	p.WSURL = httpToWS(wsSrv.URL)
	defer p.Close()

	onEv, getEv := collectEvents()
	sess, err := p.StartSession(context.Background(), "q1", onEv)
	if err != nil {
		t.Fatalf("StartSession failed: %v", err)
	}
	_ = sess.PushFrame(context.Background(), vktypes.EncodedFrame{RawBytes: make([]byte, 640)})
	if err := sess.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lastFinal(t, getEv()); got != "千问测试完成" {
		t.Fatalf("got %q", got)
	}
}

func TestBaiduProviderMock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/up":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		case "/down":
			w.Header().Set("Content-Type", "application/octet-stream")
			body := []byte(`{"err_no":0,"result_type":"TS_RESULT_TYPE_ONEBSET","result":{"word":["百度结果"]}}`)
			_, _ = w.Write(baiduPacket(0, body))
		}
	}))
	defer srv.Close()

	p := NewBaiduProvider(t.TempDir())
	p.BaseURL = srv.URL

	onEv, getEv := collectEvents()
	sess, err := p.StartSession(context.Background(), "b1", onEv)
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.PushFrame(context.Background(), vktypes.EncodedFrame{RawBytes: make([]byte, 80), FinalRange: 0x12345678}); err != nil {
		t.Fatal(err)
	}
	if err := sess.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lastFinal(t, getEv()); got != "百度结果" {
		t.Fatalf("got %q", got)
	}
}

func TestSogouProviderMock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if !strings.HasPrefix(string(b), "voice_content=opus") {
			t.Errorf("bad sogou body prefix: %q", b[:min(20, len(b))])
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 0,
			"result": []map[string]any{{"vs": []map[string]any{{"s": "搜狗结果"}}}},
		})
	}))
	defer srv.Close()

	p := NewSogouProvider(t.TempDir())
	p.Endpoint = srv.URL

	onEv, getEv := collectEvents()
	sess, err := p.StartSession(context.Background(), "sg1", onEv)
	if err != nil {
		t.Fatal(err)
	}
	_ = sess.PushFrame(context.Background(), vktypes.EncodedFrame{RawBytes: []byte{1, 2, 3, 4}})
	if err := sess.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lastFinal(t, getEv()); got != "搜狗结果" {
		t.Fatalf("got %q", got)
	}
}

func TestIflytekProviderMockAndRPL(t *testing.T) {
	// Verify progressive rpl range replacement
	tr := newIflyPGSTracker()
	txt, _, err := tr.apply([]byte(`{"code":0,"data":{"status":1,"result":{"sn":1,"ws":[{"cw":[{"w":"你好"}]}]}}}`))
	if err != nil || txt != "你好" {
		t.Fatalf("step 1 got (%q,%v)", txt, err)
	}
	txt, _, err = tr.apply([]byte(`{"code":0,"data":{"status":1,"result":{"sn":2,"ws":[{"cw":[{"w":"世"}]}]}}}`))
	if err != nil || txt != "你好世" {
		t.Fatalf("step 2 got (%q,%v)", txt, err)
	}
	txt, isLast, err := tr.apply([]byte(`{"code":0,"data":{"status":2,"result":{"sn":3,"pgs":"rpl","rg":[2,2],"ws":[{"cw":[{"w":"世界"}]}]}}}`))
	if err != nil || !isLast || txt != "你好世界" {
		t.Fatalf("step 3 got (%q,%v,%v)", txt, isLast, err)
	}

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var msg struct {
				Data struct {
					Status int `json:"status"`
				} `json:"data"`
			}
			_ = json.Unmarshal(data, &msg)
			if msg.Data.Status == 2 {
				_ = conn.Write(ctx, websocket.MessageText, []byte(`{"code":0,"data":{"status":2,"result":{"sn":1,"ws":[{"cw":[{"w":"讯飞结果"}]}]}}}`))
				return
			}
		}
	}))
	defer wsSrv.Close()

	p := NewIflytekProvider()
	p.WSURLOverride = httpToWS(wsSrv.URL)
	onEv, getEv := collectEvents()
	sess, err := p.StartSession(context.Background(), "if1", onEv)
	if err != nil {
		t.Fatal(err)
	}
	_ = sess.PushFrame(context.Background(), vktypes.EncodedFrame{RawBytes: make([]byte, 640)})
	if err := sess.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lastFinal(t, getEv()); got != "讯飞结果" {
		t.Fatalf("got %q", got)
	}
}

func TestChatterflyProviderMockAndSeal(t *testing.T) {
	sealed, err := chatterfly.Seal([]byte(`{"hello":"world"}`))
	if err != nil || sealed.Body == "" || sealed.Sec == "" || sealed.Vec == "" {
		t.Fatalf("Seal failed: %+v err=%v", sealed, err)
	}

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Srss-Cipher-Key-Type") != "1" {
			t.Errorf("missing cipher header")
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if string(data) == "{}" {
				_ = conn.Write(ctx, websocket.MessageText, []byte(`{"results":[{"is_final":true,"alternatives":[{"transcript":"Chatterfly结果。"}]}]}`))
				return
			}
		}
	}))
	defer wsSrv.Close()

	p := chatterfly.NewProvider()
	p.WSURL = httpToWS(wsSrv.URL)
	onEv, getEv := collectEvents()
	sess, err := p.StartSession(context.Background(), "cf1", onEv)
	if err != nil {
		t.Fatal(err)
	}
	_ = sess.PushFrame(context.Background(), vktypes.EncodedFrame{RawBytes: make([]byte, 640)})
	if err := sess.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lastFinal(t, getEv()); got != "Chatterfly结果。" {
		t.Fatalf("got %q", got)
	}
}

func TestQwenAppProviderMock(t *testing.T) {
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var msg struct {
				Header struct {
					Event string `json:"event"`
				} `json:"header"`
			}
			if json.Unmarshal(data, &msg) == nil {
				switch msg.Header.Event {
				case "StartRecognition":
					_ = conn.Write(ctx, websocket.MessageText, []byte(`{"header":{"event":"RecognitionStarted"}}`))
				case "StopRecognition":
					_ = conn.Write(ctx, websocket.MessageText, []byte(`{"header":{"event":"RecognitionCompleted"},"payload":{"text":"千问App结果"}}`))
					return
				}
			}
		}
	}))
	defer wsSrv.Close()

	tokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data": map[string]any{
				"domain":    httpToWS(wsSrv.URL),
				"appkey":    "ak",
				"token":     "tk",
				"timestamp": "123",
			},
		})
	}))
	defer tokSrv.Close()

	p := NewQwenAppProvider(t.TempDir())
	p.TokenURL = tokSrv.URL
	_ = p.Init(nil, "tongyi_sso_ticket=test_ticket")

	onEv, getEv := collectEvents()
	sess, err := p.StartSession(context.Background(), "qa1", onEv)
	if err != nil {
		t.Fatal(err)
	}
	_ = sess.PushFrame(context.Background(), vktypes.EncodedFrame{RawBytes: make([]byte, 640)})
	if err := sess.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lastFinal(t, getEv()); got != "千问App结果" {
		t.Fatalf("got %q", got)
	}
}

func TestBageshuoProviderMockAndSignature(t *testing.T) {
	q := bageshuoSignedQuery("3f2a7c1e-9b4d-4e8a-a1c2-5d6e7f809a1b", 1_700_000_000_000)
	if q.Get("abtest") != "6" || q.Get("sign") != "7bb9c7bc03e44cd83603facb55604fba" {
		t.Fatalf("signature mismatch: abtest=%s sign=%s", q.Get("abtest"), q.Get("sign"))
	}
	if _, ok := bageshuoOfficialURL("wss://dict-typeless.youdao.com/ws?ticket=1"); !ok {
		t.Fatal("expected valid youdao URL")
	}
	if _, ok := bageshuoOfficialURL("wss://youdao.com.evil.com/ws"); ok {
		t.Fatal("expected non-youdao URL rejected")
	}

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"connection.ready"}`))
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var msg struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(data, &msg) == nil {
				switch msg.Type {
				case "utterance.start":
					_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"utterance.ready"}`))
				case "utterance.end":
					_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"transcript.final","payload":{"fullText":"叭哥说结果"}}`))
					return
				}
			}
		}
	}))
	defer wsSrv.Close()

	ticketSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"websocketUrl": httpToWS(wsSrv.URL)},
		})
	}))
	defer ticketSrv.Close()

	p := NewBageshuoProvider(t.TempDir())
	p.BaseURL = ticketSrv.URL
	p.AllowInsecureURL = true
	_ = p.Init(nil, "DICT_PERS=test_pers")

	onEv, getEv := collectEvents()
	sess, err := p.StartSession(context.Background(), "bg1", onEv)
	if err != nil {
		t.Fatal(err)
	}
	_ = sess.PushFrame(context.Background(), vktypes.EncodedFrame{RawBytes: make([]byte, 640)})
	if err := sess.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lastFinal(t, getEv()); got != "叭哥说结果" {
		t.Fatalf("got %q", got)
	}
}

func TestBaiduPacketFraming(t *testing.T) {
	p := baiduEncodeFrame([]byte{0x01, 0x02}, 0x0a0b0c0d)
	if binary.BigEndian.Uint32(p[0:4]) != 2 || binary.BigEndian.Uint32(p[4:8]) != 0x0a0b0c0d {
		t.Fatalf("bad baidu frame header: %x", p)
	}
	var unused time.Duration
	_ = unused
}
