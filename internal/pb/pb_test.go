package pb

import (
	"bytes"
	"testing"
)

func TestRoundTripNestedAndKV(t *testing.T) {
	inner := New().S(1, "hello").V(2, 42).B(3, []byte{0xde, 0xad, 0xbe, 0xef})
	outer := New().
		V(1, 0).
		S(2, "token").
		M(3, inner).
		KV(4, "key1", "val1").
		V(9, 1<<35)

	f, err := Parse(outer.Bytes())
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if v, ok := f.Varint(1); !ok || v != 0 {
		t.Fatalf("field 1 got (%d,%v)", v, ok)
	}
	if s, ok := f.String(2); !ok || s != "token" {
		t.Fatalf("field 2 got (%q,%v)", s, ok)
	}
	sub, ok, err := f.Message(3)
	if err != nil || !ok {
		t.Fatalf("field 3 message err=%v ok=%v", err, ok)
	}
	if s, _ := sub.String(1); s != "hello" {
		t.Fatalf("sub.1 got %q", s)
	}
	if v, _ := sub.Varint(2); v != 42 {
		t.Fatalf("sub.2 got %d", v)
	}
	if b, _ := sub.Bytes(3); !bytes.Equal(b, []byte{0xde, 0xad, 0xbe, 0xef}) {
		t.Fatalf("sub.3 got %x", b)
	}
	kv, ok, err := f.Message(4)
	if err != nil || !ok {
		t.Fatalf("field 4 kv err=%v ok=%v", err, ok)
	}
	if k, _ := kv.String(1); k != "key1" {
		t.Fatalf("kv.1 got %q", k)
	}
	if v, _ := kv.String(2); v != "val1" {
		t.Fatalf("kv.2 got %q", v)
	}
	if v, _ := f.Varint(9); v != 1<<35 {
		t.Fatalf("field 9 got %d", v)
	}
}

func TestTruncatedAndBadWireType(t *testing.T) {
	if _, err := Parse([]byte{0x80}); err == nil {
		t.Fatal("expected error for truncated varint")
	}
	if _, err := Parse([]byte{(1 << 3) | 2, 0x05, 0x01}); err == nil {
		t.Fatal("expected error for truncated bytes")
	}
	if _, err := Parse([]byte{(1 << 3) | 3}); err == nil {
		t.Fatal("expected error for unsupported wire type")
	}
}
