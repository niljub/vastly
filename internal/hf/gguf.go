package hf

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strings"
)

type GGUFMeta struct {
	Architecture string
	Layers       int
	KVHeads      int
	HeadDim      int
	Heads        int
	Embed        int
	MaxContext   int
	KeyLength    int
}

func (c *Client) ReadGGUFMeta(repo, file string) (*GGUFMeta, error) {
	// Tokenizer arrays can push metadata past 8 MiB; read a generous prefix.
	const first = 16 << 20
	path := "/" + repo + "/resolve/" + c.revision + "/" + file
	buf, err := c.GetRange(path, 0, first-1)
	if err != nil {
		return nil, err
	}
	meta, err := ParseGGUFMeta(buf)
	if err != nil {
		return nil, err
	}
	return meta, nil
}

func ParseGGUFMeta(data []byte) (*GGUFMeta, error) {
	r := &sliceReader{b: data}
	magic := make([]byte, 4)
	if _, err := io.ReadFull(r, magic); err != nil {
		return nil, fmt.Errorf("gguf header: %w", err)
	}
	if string(magic) != "GGUF" {
		return nil, fmt.Errorf("not a GGUF file")
	}
	version, err := readU32(r)
	if err != nil {
		return nil, err
	}
	if version < 2 || version > 3 {
		return nil, fmt.Errorf("unsupported GGUF version %d", version)
	}
	if _, err := readU64(r); err != nil { // tensor count
		return nil, err
	}
	nkv, err := readU64(r)
	if err != nil {
		return nil, err
	}
	vals := map[string]any{}
	for i := uint64(0); i < nkv; i++ {
		key, err := readString(r)
		if err != nil {
			return nil, fmt.Errorf("gguf key: %w", err)
		}
		typ, err := readU32(r)
		if err != nil {
			return nil, err
		}
		skip := strings.HasPrefix(key, "tokenizer.")
		v, err := readValue(r, typ, skip)
		if err != nil {
			return nil, fmt.Errorf("gguf value %s: %w", key, err)
		}
		if !skip {
			vals[key] = v
		}
	}
	arch, _ := vals["general.architecture"].(string)
	meta := &GGUFMeta{Architecture: arch}
	if arch == "" {
		return meta, nil
	}
	meta.Layers = asInt(vals[arch+".block_count"])
	meta.Heads = asInt(vals[arch+".attention.head_count"])
	meta.KVHeads = asInt(vals[arch+".attention.head_count_kv"])
	if meta.KVHeads == 0 {
		meta.KVHeads = meta.Heads
	}
	meta.Embed = asInt(vals[arch+".embedding_length"])
	meta.MaxContext = asInt(vals[arch+".context_length"])
	meta.KeyLength = asInt(vals[arch+".attention.key_length"])
	meta.HeadDim = meta.KeyLength
	if meta.HeadDim == 0 && meta.Heads > 0 && meta.Embed > 0 {
		meta.HeadDim = meta.Embed / meta.Heads
	}
	return meta, nil
}

func asInt(v any) int {
	switch n := v.(type) {
	case uint8:
		return int(n)
	case int8:
		return int(n)
	case uint16:
		return int(n)
	case int16:
		return int(n)
	case uint32:
		return int(n)
	case int32:
		return int(n)
	case uint64:
		if n > math.MaxInt {
			return math.MaxInt
		}
		return int(n)
	case int64:
		return int(n)
	default:
		return 0
	}
}

type sliceReader struct {
	b []byte
	i int
}

func (s *sliceReader) Read(p []byte) (int, error) {
	if s.i >= len(s.b) {
		return 0, io.EOF
	}
	n := copy(p, s.b[s.i:])
	s.i += n
	return n, nil
}

func readU32(r io.Reader) (uint32, error) {
	var buf [4]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(buf[:]), nil
}

func readU64(r io.Reader) (uint64, error) {
	var buf [8]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(buf[:]), nil
}

func readString(r io.Reader) (string, error) {
	n, err := readU64(r)
	if err != nil {
		return "", err
	}
	if n > 32<<20 {
		return "", fmt.Errorf("gguf string too large")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

func readValue(r io.Reader, typ uint32, skip bool) (any, error) {
	switch typ {
	case 0:
		var b [1]byte
		_, err := io.ReadFull(r, b[:])
		return b[0], err
	case 1:
		var b [1]byte
		_, err := io.ReadFull(r, b[:])
		return int8(b[0]), err
	case 2:
		var buf [2]byte
		_, err := io.ReadFull(r, buf[:])
		return binary.LittleEndian.Uint16(buf[:]), err
	case 3:
		var buf [2]byte
		_, err := io.ReadFull(r, buf[:])
		return int16(binary.LittleEndian.Uint16(buf[:])), err
	case 4:
		v, err := readU32(r)
		return v, err
	case 5:
		v, err := readU32(r)
		return int32(v), err
	case 6:
		var buf [4]byte
		_, err := io.ReadFull(r, buf[:])
		return math.Float32frombits(binary.LittleEndian.Uint32(buf[:])), err
	case 7:
		var b [1]byte
		_, err := io.ReadFull(r, b[:])
		return b[0] != 0, err
	case 8:
		if skip {
			n, err := readU64(r)
			if err != nil {
				return nil, err
			}
			_, err = io.CopyN(io.Discard, r, int64(n))
			return nil, err
		}
		return readString(r)
	case 9:
		at, err := readU32(r)
		if err != nil {
			return nil, err
		}
		n, err := readU64(r)
		if err != nil {
			return nil, err
		}
		for i := uint64(0); i < n; i++ {
			if _, err := readValue(r, at, true); err != nil {
				return nil, err
			}
		}
		return nil, nil
	case 10:
		return readU64(r)
	case 11:
		v, err := readU64(r)
		return int64(v), err
	case 12:
		var buf [8]byte
		_, err := io.ReadFull(r, buf[:])
		return math.Float64frombits(binary.LittleEndian.Uint64(buf[:])), err
	default:
		return nil, fmt.Errorf("unknown gguf type %d", typ)
	}
}
