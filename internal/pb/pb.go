package pb

import (
	"errors"
	"fmt"
)

// AppendUvarint appends an unsigned base-128 varint to out.
func AppendUvarint(out []byte, n uint64) []byte {
	for n >= 0x80 {
		out = append(out, byte((n&0x7f)|0x80))
		n >>= 7
	}
	return append(out, byte(n))
}

// Buf is a minimal protobuf wire encoder mirroring crates/core/src/pb.rs.
type Buf struct {
	Data []byte
}

func New() *Buf {
	return &Buf{}
}

func (b *Buf) V(field uint64, value uint64) *Buf {
	b.Data = AppendUvarint(b.Data, field<<3)
	b.Data = AppendUvarint(b.Data, value)
	return b
}

func (b *Buf) B(field uint64, value []byte) *Buf {
	b.Data = AppendUvarint(b.Data, (field<<3)|2)
	b.Data = AppendUvarint(b.Data, uint64(len(value)))
	b.Data = append(b.Data, value...)
	return b
}

func (b *Buf) S(field uint64, value string) *Buf {
	return b.B(field, []byte(value))
}

func (b *Buf) M(field uint64, sub *Buf) *Buf {
	if sub == nil {
		return b.B(field, nil)
	}
	return b.B(field, sub.Data)
}

// KV encodes a submessage {1: k, 2: v}.
func (b *Buf) KV(field uint64, k, v string) *Buf {
	return b.M(field, New().S(1, k).S(2, v))
}

func (b *Buf) Bytes() []byte {
	return b.Data
}

// WireKind matches pb::Val in Rust.
type WireKind uint8

const (
	KindVarint WireKind = iota
	KindBytes
	KindFixed
)

// Val represents a decoded protobuf field value.
type Val struct {
	Kind   WireKind
	Varint uint64
	Bytes  []byte
}

// FieldEntry is one decoded (fieldNumber, value) pair in wire order.
type FieldEntry struct {
	Field uint64
	Val   Val
}

// Fields holds decoded protobuf entries.
type Fields struct {
	Entries []FieldEntry
}

// ReadVarint reads one unsigned varint from buf starting at *idx.
func ReadVarint(buf []byte, idx *int) (uint64, error) {
	var v uint64
	var shift uint32
	for {
		if *idx >= len(buf) || shift >= 64 {
			return 0, errors.New("protobuf varint truncated")
		}
		b := buf[*idx]
		*idx++
		v |= uint64(b&0x7f) << shift
		if b < 0x80 {
			return v, nil
		}
		shift += 7
	}
}

// Parse decodes a protobuf wire buffer into Fields.
func Parse(buf []byte) (*Fields, error) {
	var out []FieldEntry
	i := 0
	for i < len(buf) {
		tag, err := ReadVarint(buf, &i)
		if err != nil {
			return nil, err
		}
		field := tag >> 3
		switch tag & 7 {
		case 0:
			v, err := ReadVarint(buf, &i)
			if err != nil {
				return nil, err
			}
			out = append(out, FieldEntry{Field: field, Val: Val{Kind: KindVarint, Varint: v}})
		case 1:
			if i+8 > len(buf) {
				return nil, errors.New("protobuf fixed64 truncated")
			}
			i += 8
			out = append(out, FieldEntry{Field: field, Val: Val{Kind: KindFixed}})
		case 5:
			if i+4 > len(buf) {
				return nil, errors.New("protobuf fixed32 truncated")
			}
			i += 4
			out = append(out, FieldEntry{Field: field, Val: Val{Kind: KindFixed}})
		case 2:
			n, err := ReadVarint(buf, &i)
			if err != nil {
				return nil, err
			}
			if n > uint64(len(buf)-i) {
				return nil, errors.New("protobuf bytes field truncated")
			}
			b := make([]byte, int(n))
			copy(b, buf[i:i+int(n)])
			i += int(n)
			out = append(out, FieldEntry{Field: field, Val: Val{Kind: KindBytes, Bytes: b}})
		default:
			return nil, fmt.Errorf("unsupported protobuf wire type %d", tag&7)
		}
	}
	return &Fields{Entries: out}, nil
}

func (f *Fields) Bytes(field uint64) ([]byte, bool) {
	if f == nil {
		return nil, false
	}
	for _, e := range f.Entries {
		if e.Field == field && e.Val.Kind == KindBytes {
			return e.Val.Bytes, true
		}
	}
	return nil, false
}

func (f *Fields) Varint(field uint64) (uint64, bool) {
	if f == nil {
		return 0, false
	}
	for _, e := range f.Entries {
		if e.Field == field && e.Val.Kind == KindVarint {
			return e.Val.Varint, true
		}
	}
	return 0, false
}

func (f *Fields) String(field uint64) (string, bool) {
	b, ok := f.Bytes(field)
	if !ok {
		return "", false
	}
	return string(b), true
}

func (f *Fields) Message(field uint64) (*Fields, bool, error) {
	b, ok := f.Bytes(field)
	if !ok {
		return nil, false, nil
	}
	sub, err := Parse(b)
	if err != nil {
		return nil, true, err
	}
	return sub, true, nil
}
