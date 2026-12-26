package providers

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/fumayulaa/voicekey-go/internal/pb"
	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

const (
	wetypePacketsPerRequest = 6
	wetypeHost              = "wetype.weixin.qq.com"
	wetypeSignKey           = "zN7rB3bL4pO8jW1o"
	wetypeVersion           = "2.2.3(657)"
	wetypeOSType            = "5"
	wetypePlatform          = "2"
	wetypeDeviceModel       = "Mac16,12"
	wetypeCmdDH             = 2_147_483_646
	wetypeCmdUIN            = 0x7FFF_FDFD
	wetypeCmdNotify         = 8074
	wetypeCmdVoice          = 4548
	wetypeCacheFile         = "wetype.json"
	wetypePollAttempts      = 8
	wetypePollInterval      = 250 * time.Millisecond
)

var wetypeBootKey = []byte("D4Y5U3Y2M0C0T7N4P1P7O2N6E1I2Y1U6")

// secp128r1 exact curve parameters from crates/core/src/wetype.rs.
var (
	secp128r1P, _  = new(big.Int).SetString("FFFFFFFDFFFFFFFFFFFFFFFFFFFFFFFF", 16)
	secp128r1A, _  = new(big.Int).SetString("FFFFFFFDFFFFFFFFFFFFFFFFFFFFFFFC", 16)
	secp128r1B, _  = new(big.Int).SetString("E87579C11079F43DD824993C2CEE5ED3", 16)
	secp128r1N, _  = new(big.Int).SetString("FFFFFFFE0000000075A30D1B9038A115", 16)
	secp128r1Gx, _ = new(big.Int).SetString("161FF7528B899B2D0C28607CA52C5B86", 16)
	secp128r1Gy, _ = new(big.Int).SetString("CF5AC8395BAFEB13C02DA292DDED7A83", 16)
)

type secpPoint struct {
	x, y *big.Int
}

func secpAdd(p1, p2 *secpPoint) *secpPoint {
	if p1 == nil {
		return p2
	}
	if p2 == nil {
		return p1
	}
	P := secp128r1P
	if p1.x.Cmp(p2.x) == 0 {
		sumY := new(big.Int).Add(p1.y, p2.y)
		sumY.Mod(sumY, P)
		if sumY.Sign() == 0 {
			return nil
		}
	}
	var slope *big.Int
	if p1.x.Cmp(p2.x) == 0 && p1.y.Cmp(p2.y) == 0 {
		// (3*x1^2 + A) / (2*y1) mod P
		num := new(big.Int).Mul(p1.x, p1.x)
		num.Mul(num, big.NewInt(3))
		num.Add(num, secp128r1A)
		num.Mod(num, P)
		den := new(big.Int).Mul(big.NewInt(2), p1.y)
		den.ModInverse(den, P)
		slope = new(big.Int).Mul(num, den)
		slope.Mod(slope, P)
	} else {
		num := new(big.Int).Sub(p2.y, p1.y)
		num.Mod(num, P)
		den := new(big.Int).Sub(p2.x, p1.x)
		den.Mod(den, P)
		den.ModInverse(den, P)
		slope = new(big.Int).Mul(num, den)
		slope.Mod(slope, P)
	}
	x3 := new(big.Int).Mul(slope, slope)
	x3.Sub(x3, p1.x)
	x3.Sub(x3, p2.x)
	x3.Mod(x3, P)

	y3 := new(big.Int).Sub(p1.x, x3)
	y3.Mul(y3, slope)
	y3.Sub(y3, p1.y)
	y3.Mod(y3, P)
	return &secpPoint{x: x3, y: y3}
}

func secpScalarMul(k *big.Int, pt *secpPoint) *secpPoint {
	var res *secpPoint
	addend := pt
	for i := 0; i < k.BitLen(); i++ {
		if k.Bit(i) == 1 {
			res = secpAdd(res, addend)
		}
		addend = secpAdd(addend, addend)
	}
	return res
}

func secp128r1Keypair() (*big.Int, string) {
	nMinus1 := new(big.Int).Sub(secp128r1N, big.NewInt(1))
	G := &secpPoint{x: secp128r1Gx, y: secp128r1Gy}
	for {
		r, err := rand.Int(rand.Reader, nMinus1)
		if err != nil {
			continue
		}
		k := new(big.Int).Add(r, big.NewInt(1))
		pub := secpScalarMul(k, G)
		if pub != nil {
			return k, fmt.Sprintf("04%032X%032X", pub.x, pub.y)
		}
	}
}

func secp128r1SharedX(k *big.Int, pubHex string) (string, error) {
	if len(pubHex) != 66 || !strings.HasPrefix(pubHex, "04") {
		return "", errors.New("wetype invalid server public key")
	}
	x, okX := new(big.Int).SetString(pubHex[2:34], 16)
	y, okY := new(big.Int).SetString(pubHex[34:66], 16)
	if !okX || !okY {
		return "", errors.New("wetype invalid server public key hex")
	}
	pt := secpScalarMul(k, &secpPoint{x: x, y: y})
	if pt == nil {
		return "", errors.New("wetype shared point at infinity")
	}
	return fmt.Sprintf("%032X", pt.x), nil
}

// SnappyCompress emits literal-only 60-byte chunks matching wetype.rs::snappy::compress.
func SnappyCompress(data []byte) []byte {
	var out []byte
	out = pb.AppendUvarint(out, uint64(len(data)))
	for len(data) > 0 {
		n := len(data)
		if n > 60 {
			n = 60
		}
		out = append(out, byte((n-1)<<2))
		out = append(out, data[:n]...)
		data = data[n:]
	}
	return out
}

// SnappyDecompress implements full Snappy decompression matching wetype.rs::snappy::decompress.
func SnappyDecompress(buf []byte) ([]byte, error) {
	i := 0
	lengthU64, err := pb.ReadVarint(buf, &i)
	if err != nil {
		return nil, err
	}
	length := int(lengthU64)
	out := make([]byte, 0, length)
	readByte := func() (int, error) {
		if i >= len(buf) {
			return 0, errors.New("snappy truncated")
		}
		b := buf[i]
		i++
		return int(b), nil
	}
	copyBack := func(off, n int) error {
		if off == 0 || off > len(out) || len(out)+n > length {
			return errors.New("snappy copy out of bounds")
		}
		for j := 0; j < n; j++ {
			out = append(out, out[len(out)-off])
		}
		return nil
	}
	for i < len(buf) {
		tag, err := readByte()
		if err != nil {
			return nil, err
		}
		switch tag & 3 {
		case 0:
			n := tag >> 2
			if n >= 60 {
				width := n - 59
				n = 0
				for k := 0; k < width; k++ {
					b, err := readByte()
					if err != nil {
						return nil, err
					}
					n |= b << (8 * k)
				}
			}
			n++
			if i+n > len(buf) || len(out)+n > length {
				return nil, errors.New("snappy literal out of bounds")
			}
			out = append(out, buf[i:i+n]...)
			i += n
		case 1:
			lo, err := readByte()
			if err != nil {
				return nil, err
			}
			if err := copyBack(((tag>>5)<<8)|lo, ((tag>>2)&7)+4); err != nil {
				return nil, err
			}
		case 2:
			b0, err := readByte()
			if err != nil {
				return nil, err
			}
			b1, err := readByte()
			if err != nil {
				return nil, err
			}
			if err := copyBack(b0|(b1<<8), (tag>>2)+1); err != nil {
				return nil, err
			}
		default:
			off := 0
			for k := 0; k < 4; k++ {
				b, err := readByte()
				if err != nil {
					return nil, err
				}
				off |= b << (8 * k)
			}
			if err := copyBack(off, (tag>>2)+1); err != nil {
				return nil, err
			}
		}
	}
	if len(out) != length {
		return nil, errors.New("snappy length mismatch")
	}
	return out, nil
}

func aes256ECBEncrypt(key, data []byte) ([]byte, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	bs := blk.BlockSize()
	pad := bs - (len(data) % bs)
	padded := make([]byte, len(data)+pad)
	copy(padded, data)
	for i := len(data); i < len(padded); i++ {
		padded[i] = byte(pad)
	}
	out := make([]byte, len(padded))
	for i := 0; i < len(padded); i += bs {
		blk.Encrypt(out[i:i+bs], padded[i:i+bs])
	}
	return out, nil
}

func aes256ECBDecrypt(key, data []byte) ([]byte, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	bs := blk.BlockSize()
	if len(data) == 0 || len(data)%bs != 0 {
		return nil, errors.New("aes ecb invalid ciphertext length")
	}
	out := make([]byte, len(data))
	for i := 0; i < len(data); i += bs {
		blk.Decrypt(out[i:i+bs], data[i:i+bs])
	}
	pad := int(out[len(out)-1])
	if pad == 0 || pad > bs || pad > len(out) {
		return nil, errors.New("aes ecb invalid pkcs7 padding")
	}
	for i := len(out) - pad; i < len(out); i++ {
		if int(out[i]) != pad {
			return nil, errors.New("aes ecb invalid pkcs7 padding")
		}
	}
	return out[:len(out)-pad], nil
}

func md5Upper(b []byte) string {
	s := md5.Sum(b)
	return strings.ToUpper(hex.EncodeToString(s[:]))
}

type wetypeIdentity struct {
	Device string `json:"device"`
	UIN    string `json:"uin"`
}

type wetypeReply struct {
	status  uint64
	headers map[string]string
	body    []byte
}

type wetypeClient struct {
	dataDir      string
	wsURL        string
	conn         *websocket.Conn
	dead         bool
	task         uint64
	uin          string
	device       string
	sessionKey   []byte
	serverPublic string
	uinToken     string
}

func openWeTypeClient(ctx context.Context, dataDir, wsURL string) (*wetypeClient, error) {
	conn, err := dialWS(ctx, wsURL, nil, []string{"wxws_pb"})
	if err != nil {
		return nil, err
	}
	c := &wetypeClient{
		dataDir: dataDir,
		wsURL:   wsURL,
		conn:    conn,
		uin:     "0",
	}
	if err := c.handshake(ctx); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "handshake failed")
		return nil, err
	}
	return c, nil
}

func (c *wetypeClient) close() {
	c.dead = true
	if c.conn != nil {
		_ = c.conn.Close(websocket.StatusNormalClosure, "")
	}
}

func (c *wetypeClient) handshake(ctx context.Context) error {
	if _, err := c.roundtrip(ctx, "/timestamp", nil, 0, "1", ""); err != nil {
		return err
	}
	var saved wetypeIdentity
	hasSaved := settings.LoadCache(c.dataDir, wetypeCacheFile, &saved) == nil && saved.Device != ""
	if hasSaved {
		c.device = saved.Device
		c.uin = saved.UIN
		if err := c.exchangeKey(ctx, false); err != nil {
			if err := c.register(ctx); err != nil {
				return err
			}
		}
	} else {
		if err := c.register(ctx); err != nil {
			return err
		}
	}
	if !hasSaved || saved.Device != c.device || saved.UIN != c.uin {
		_ = settings.SaveCache(c.dataDir, wetypeCacheFile, wetypeIdentity{Device: c.device, UIN: c.uin})
	}
	body, err := aes256ECBEncrypt(c.sessionKey, nil)
	if err != nil {
		return err
	}
	_, err = c.roundtrip(ctx, "/api_v2", body, wetypeCmdNotify, "1", "")
	return err
}

func (c *wetypeClient) exchangeKey(ctx context.Context, needUIN bool) error {
	k, pubHex := secp128r1Keypair()
	req := pb.New().S(1, pubHex).S(2, pubHex)
	if needUIN {
		req.V(3, 1)
	}
	req.S(4, c.device)
	if !needUIN {
		uinNum, _ := strconv.ParseUint(c.uin, 10, 64)
		req.V(5, uinNum)
	}
	req.S(7, "").S(8, wetypeDeviceModel).S(9, "")
	encReq, err := aes256ECBEncrypt(wetypeBootKey, req.Bytes())
	if err != nil {
		return err
	}
	body, err := c.request(ctx, "/oauth_pubkey_v2", encReq, wetypeCmdDH, "")
	if err != nil {
		return err
	}
	plain, err := aes256ECBDecrypt(wetypeBootKey, body)
	if err != nil {
		return err
	}
	f, err := pb.Parse(plain)
	if err != nil {
		return err
	}
	serverPub, ok := f.String(2)
	if !ok || serverPub == "" {
		return errors.New("wetype key exchange missing server pubkey")
	}
	token, hasTok := f.String(4)
	if needUIN && !hasTok {
		return errors.New("wetype key exchange missing uin token")
	}
	shared, err := secp128r1SharedX(k, serverPub)
	if err != nil {
		return err
	}
	c.sessionKey = []byte(shared)
	c.serverPublic = serverPub
	c.uinToken = token
	return nil
}

func (c *wetypeClient) register(ctx context.Context) error {
	c.uin = "0"
	pad := 17 - len(wetypeDeviceModel)
	if pad < 0 {
		pad = 0
	}
	body := fmt.Sprintf("MAC%s%s%s", strings.Repeat("0", pad), wetypeDeviceModel, randLower(12))
	c.device = body + md5Upper([]byte(body+wetypeSignKey))
	if err := c.exchangeKey(ctx, true); err != nil {
		return err
	}
	req := pb.New().S(1, c.device).S(2, c.serverPublic).S(4, c.uinToken)
	encReq, err := aes256ECBEncrypt(c.sessionKey, req.Bytes())
	if err != nil {
		return err
	}
	r, err := c.request(ctx, "/gen_uin_v2", encReq, wetypeCmdUIN, c.uinToken)
	if err != nil {
		return err
	}
	plain, err := aes256ECBDecrypt(c.sessionKey, r)
	if err != nil {
		return err
	}
	f, err := pb.Parse(plain)
	if err != nil {
		return err
	}
	issued, ok := f.Varint(2)
	if !ok || issued == 0 {
		return errors.New("wetype did not issue UIN")
	}
	c.uin = strconv.FormatUint(issued, 10)
	return nil
}

func (c *wetypeClient) voice(ctx context.Context, voiceID string, opusData []byte, seq uint64, total int, isEnd bool) (string, string, error) {
	inner := pb.New().S(2, voiceID)
	if len(opusData) > 0 {
		inner.B(4, opusData)
	}
	inner.V(5, 5)
	if isEnd {
		inner.V(6, 1)
	}
	inner.V(7, seq)
	if total > 0 {
		inner.V(11, uint64(total))
	}
	inner.V(22, 1).V(23, 1).V(24, 1)
	outer := pb.New().M(1, inner)
	encBody, err := aes256ECBEncrypt(c.sessionKey, SnappyCompress(outer.Bytes()))
	if err != nil {
		return "", "", err
	}
	r, err := c.roundtrip(ctx, "/api_v2", encBody, wetypeCmdVoice, "2", "")
	if err != nil {
		return "", "", err
	}
	if r.status != 200 || len(r.body) == 0 {
		return "", "", fmt.Errorf("wetype voice request HTTP %d", r.status)
	}
	plain, err := aes256ECBDecrypt(c.sessionKey, r.body)
	if err != nil {
		return "", "", err
	}
	comp := r.headers["Kb-CompressionType"]
	if comp == "" {
		comp = r.headers["CompressionType"]
	}
	if comp == "2" {
		plain, err = SnappyDecompress(plain)
		if err != nil {
			return "", "", err
		}
	}
	top, err := pb.Parse(plain)
	if err != nil {
		return "", "", err
	}
	innerBytes, ok := top.Bytes(1)
	if !ok {
		innerBytes = plain
	}
	f, err := pb.Parse(innerBytes)
	if err != nil {
		return "", "", err
	}
	text, _ := f.String(4)
	polished, _ := f.String(14)
	return text, polished, nil
}

func (c *wetypeClient) request(ctx context.Context, path string, body []byte, cmd uint64, token string) ([]byte, error) {
	r, err := c.roundtrip(ctx, path, body, cmd, "1", token)
	if err != nil {
		return nil, err
	}
	if r.status != 200 || len(r.body) == 0 {
		return nil, fmt.Errorf("wetype %s status %d", path, r.status)
	}
	return r.body, nil
}

func (c *wetypeClient) roundtrip(ctx context.Context, path string, body []byte, cmd uint64, compress, token string) (wetypeReply, error) {
	r, err := c.roundtripInner(ctx, path, body, cmd, compress, token)
	if err != nil {
		c.dead = true
	}
	return r, err
}

func (c *wetypeClient) roundtripInner(ctx context.Context, path string, body []byte, cmd uint64, compress, token string) (wetypeReply, error) {
	dh := cmd == wetypeCmdDH
	genUIN := cmd == wetypeCmdUIN
	if !dh && !genUIN {
		c.task++
	}
	taskID := c.task
	if dh || genUIN {
		taskID = cmd
	}
	trace := randLower(16)
	bodyMD5 := md5Upper(body)
	ts := strconv.FormatInt(nowMS(), 10)
	cmdStr := strconv.FormatUint(cmd, 10)
	taskStr := strconv.FormatUint(taskID, 10)

	var signed []string
	switch {
	case dh:
		signed = []string{wetypeOSType, wetypeVersion, wetypePlatform, ts, bodyMD5, trace, cmdStr}
	case genUIN:
		signed = []string{wetypeOSType, wetypeVersion, wetypePlatform, ts, bodyMD5, token, trace, cmdStr}
	default:
		signed = []string{wetypeOSType, wetypeVersion, wetypePlatform, cmdStr, "0", ts, bodyMD5, c.uin, trace, taskStr}
	}
	sum := sha256.Sum256([]byte(strings.Join(signed, "") + wetypeSignKey))
	sign := strings.ToUpper(hex.EncodeToString(sum[:]))

	type kv struct{ k, v string }
	var headers []kv
	if token != "" {
		headers = append(headers, kv{"Kb-GenUinToken", token})
	}
	headers = append(headers, kv{"Kb-Uin", c.uin})
	if dh || genUIN {
		headers = append(headers, kv{"Kb-DeviceCodeRestrictionV2", "1"})
	}
	if !dh {
		if len(c.sessionKey) >= 4 {
			headers = append(headers, kv{"Kb-SharedKeySuffix", string(c.sessionKey[len(c.sessionKey)-4:])})
		}
		headers = append(headers, kv{"Kb-CmdId", cmdStr})
		headers = append(headers, kv{"Kb-SubCmdId", "0"})
	}
	headers = append(headers,
		kv{"Kb-OsType", wetypeOSType},
		kv{"Kb-Version", wetypeVersion},
		kv{"Kb-SystemVersion", "27.0.0"},
		kv{"Kb-PackageType", "3"},
		kv{"Use_DebugNet", "0"},
		kv{"Kb-TimeStamp", ts},
		kv{"Kb-BodyMd5", bodyMD5},
		kv{"Kb-TraceId", trace},
		kv{"Kb-TaskId", taskStr},
		kv{"Kb-Scene", "2"},
		kv{"Kb-Sign", sign},
		kv{"Content-Length", strconv.Itoa(len(body))},
		kv{"Kb-CompressionType", compress},
		kv{"Content-Type", "application/octet-stream"},
		kv{"HOST", wetypeHost},
	)

	httpPB := pb.New().S(1, "POST").S(3, path).S(4, "")
	for _, h := range headers {
		httpPB.KV(5, h.k, h.v)
	}
	httpPB.B(6, body)
	frame := pb.New().V(1, 0).V(2, 0).V(3, taskID).M(5, httpPB)

	if err := c.conn.Write(ctx, websocket.MessageBinary, frame.Bytes()); err != nil {
		return wetypeReply{}, err
	}
	readCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, raw, err := c.conn.Read(readCtx)
	if err != nil {
		return wetypeReply{}, err
	}
	top, err := pb.Parse(raw)
	if err != nil {
		return wetypeReply{}, err
	}
	var fields *pb.Fields
	if inner, ok := top.Bytes(4); ok {
		fields, err = pb.Parse(inner)
		if err != nil {
			return wetypeReply{}, err
		}
	} else {
		fields = &pb.Fields{}
	}
	outHeaders := map[string]string{}
	for _, e := range fields.Entries {
		if e.Field == 5 || e.Val.Kind != pb.KindBytes {
			continue
		}
		kvf, err := pb.Parse(e.Val.Bytes)
		if err != nil || len(kvf.Entries) < 2 {
			continue
		}
		if kvf.Entries[0].Val.Kind == pb.KindBytes && kvf.Entries[1].Val.Kind == pb.KindBytes {
			outHeaders[string(kvf.Entries[0].Val.Bytes)] = string(kvf.Entries[1].Val.Bytes)
		}
	}
	status, _ := fields.Varint(2)
	respBody, _ := fields.Bytes(5)
	return wetypeReply{status: status, headers: outHeaders, body: respBody}, nil
}

// WeTypeProvider implements WeType cloud ASR (protobuf HTTP over WSS + Snappy + AES-256-ECB + secp128r1 ECDH).
type WeTypeProvider struct {
	DataDir      string
	WSURL        string
	PollAttempts int
	PollInterval time.Duration

	mu     sync.Mutex
	client *wetypeClient
}

func NewWeTypeProvider(dataDir string) *WeTypeProvider {
	return &WeTypeProvider{
		DataDir:      dataDir,
		WSURL:        "wss://" + wetypeHost + "/",
		PollAttempts: wetypePollAttempts,
		PollInterval: wetypePollInterval,
	}
}

func (p *WeTypeProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      "wetype",
		Name:    "微信输入法",
		Version: "1.0.0",
		API:     "v1",
		Kind:    "cloud",
		Builtin: true,
		Audio: vktypes.AudioSpec{
			Codec:      vktypes.CodecOpus,
			SampleRate: 16000,
			FrameMS:       20,
			LeadSilenceMS: 200,
			OpusApp:    vktypes.OpusAppAudio,
			Bitrate:    64000,
			Complexity: 9,
		},
		Auth: vktypes.AuthSpec{Type: "none"},
		Net:  vktypes.NetSpec{AllowedHosts: []string{wetypeHost}},
	}
}

func (p *WeTypeProvider) Init(cfg map[string]any, _ string) error {
	if v := cfgString(cfg, "ws_url"); v != "" {
		p.WSURL = v
	}
	return nil
}

func (p *WeTypeProvider) VerifyAuth(_ context.Context, _ string) error { return nil }

func (p *WeTypeProvider) Prewarm(ctx context.Context) error {
	p.mu.Lock()
	if p.client != nil && !p.client.dead {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()
	c, err := openWeTypeClient(ctx, p.DataDir, p.WSURL)
	if err != nil {
		return err
	}
	p.mu.Lock()
	if p.client == nil || p.client.dead {
		p.client = c
	} else {
		c.close()
	}
	p.mu.Unlock()
	return nil
}

func (p *WeTypeProvider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.client != nil {
		p.client.close()
		p.client = nil
	}
	return nil
}

func (p *WeTypeProvider) takeClient(ctx context.Context) (*wetypeClient, bool, error) {
	p.mu.Lock()
	c := p.client
	p.client = nil
	p.mu.Unlock()
	if c != nil && !c.dead {
		return c, true, nil
	}
	c, err := openWeTypeClient(ctx, p.DataDir, p.WSURL)
	return c, false, err
}

func (p *WeTypeProvider) putClient(c *wetypeClient) {
	if c == nil || c.dead {
		return
	}
	p.mu.Lock()
	if p.client == nil || p.client.dead {
		p.client = c
	} else {
		c.close()
	}
	p.mu.Unlock()
}

func (p *WeTypeProvider) StartSession(ctx context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	c, reused, err := p.takeClient(ctx)
	if err != nil {
		return nil, err
	}
	return &wetypeSession{
		p:         p,
		c:         c,
		reused:    reused,
		sessionID: sessionID,
		onEvent:   onEvent,
		voiceID:   randUUIDSimple(),
		start:     time.Now(),
	}, nil
}

type wetypeSession struct {
	p         *WeTypeProvider
	c         *wetypeClient
	reused    bool
	sessionID string
	onEvent   func(vktypes.TranscriptEvent)
	voiceID   string
	start     time.Time

	mu       sync.Mutex
	stateMu  sync.Mutex
	packets  [][]byte
	seq      uint64
	total    int
	text     string
	polished string
	closed   bool
}

func (s *wetypeSession) sendPacket(ctx context.Context, opusData []byte, seq uint64, isEnd bool) error {
	text, polished, err := s.c.voice(ctx, s.voiceID, opusData, seq, s.total, isEnd)
	if err != nil && s.reused {
		s.c.close()
		nc, nerr := openWeTypeClient(ctx, s.p.DataDir, s.p.WSURL)
		if nerr != nil {
			return nerr
		}
		s.c = nc
		s.reused = false
		text, polished, err = s.c.voice(ctx, s.voiceID, opusData, seq, s.total, isEnd)
	}
	s.reused = false
	if err != nil {
		return err
	}
	if text != "" {
		s.text = text
		emitEvent(s.onEvent, "wetype", s.sessionID, vktypes.EventPartial, text, "", 0, false, s.start)
	}
	if polished != "" {
		s.polished = polished
	}
	return nil
}

func (s *wetypeSession) uploadBatch(ctx context.Context, batch [][]byte, isEnd bool) error {
	s.seq++
	var framed bytes.Buffer
	if s.seq == 1 {
		framed.WriteString("#!OPUS_RAW_V1")
		framed.Write([]byte{2, 1, 0})
	}
	for _, pkt := range batch {
		framed.WriteByte(byte(len(pkt) & 0xff))
		framed.WriteByte(byte(len(pkt) >> 8))
		framed.Write(pkt)
	}
	s.total += framed.Len()
	return s.sendPacket(ctx, framed.Bytes(), s.seq, isEnd)
}

func (s *wetypeSession) PushFrame(ctx context.Context, frame vktypes.EncodedFrame) error {
	s.stateMu.Lock()
	if s.closed {
		s.stateMu.Unlock()
		return nil
	}
	pkt := make([]byte, len(frame.RawBytes))
	copy(pkt, frame.RawBytes)
	s.packets = append(s.packets, pkt)
	if len(s.packets) < wetypePacketsPerRequest {
		s.stateMu.Unlock()
		return nil
	}
	batch := s.packets
	s.packets = nil
	s.stateMu.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.stateMu.Lock()
	closed := s.closed
	s.stateMu.Unlock()
	if closed {
		return nil
	}
	return s.uploadBatch(ctx, batch, false)
}

func (s *wetypeSession) Finish(ctx context.Context) error {
	s.stateMu.Lock()
	if s.closed {
		s.stateMu.Unlock()
		return nil
	}
	s.closed = true
	batch := s.packets
	s.packets = nil
	s.stateMu.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.uploadBatch(ctx, batch, true); err != nil {
		s.c.close()
		emitEvent(s.onEvent, "wetype", s.sessionID, vktypes.EventError, "", err.Error(), 0, true, s.start)
		return err
	}
	attempts := s.p.PollAttempts
	if attempts <= 0 {
		attempts = wetypePollAttempts
	}
	interval := s.p.PollInterval
	if interval <= 0 {
		interval = wetypePollInterval
	}
	for i := 0; i < attempts && s.polished == ""; i++ {
		select {
		case <-time.After(interval):
		case <-ctx.Done():
			break
		}
		if err := s.sendPacket(ctx, nil, 0, true); err != nil {
			s.c.close()
			if s.text == "" {
				emitEvent(s.onEvent, "wetype", s.sessionID, vktypes.EventError, "", err.Error(), 0, true, s.start)
				return err
			}
			break
		}
	}
	text := s.polished
	if text == "" {
		text = s.text
	}
	s.p.putClient(s.c)
	emitEvent(s.onEvent, "wetype", s.sessionID, vktypes.EventFinal, text, "", 0, false, s.start)
	return nil
}

func (s *wetypeSession) Cancel() error {
	s.stateMu.Lock()
	if s.closed {
		s.stateMu.Unlock()
		return nil
	}
	s.closed = true
	s.packets = nil
	s.stateMu.Unlock()
	s.c.close()
	return nil
}
