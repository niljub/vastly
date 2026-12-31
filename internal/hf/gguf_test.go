package hf

import (
	"encoding/binary"
	"testing"
)

func TestParseGGUFMeta(t *testing.T) {
	buf := buildTinyGGUF()
	meta, err := ParseGGUFMeta(buf)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Architecture != "qwen2" || meta.Layers != 28 || meta.KVHeads != 4 || meta.HeadDim != 128 {
		t.Fatalf("%+v", meta)
	}
}

func buildTinyGGUF() []byte {
	var b []byte
	putU32 := func(v uint32) {
		var tmp [4]byte
		binary.LittleEndian.PutUint32(tmp[:], v)
		b = append(b, tmp[:]...)
	}
	putU64 := func(v uint64) {
		var tmp [8]byte
		binary.LittleEndian.PutUint64(tmp[:], v)
		b = append(b, tmp[:]...)
	}
	putStr := func(s string) {
		putU64(uint64(len(s)))
		b = append(b, s...)
	}
	b = append(b, []byte("GGUF")...)
	putU32(3)
	putU64(0) // tensors
	putU64(6) // kv count
	putStr("general.architecture")
	putU32(8)
	putStr("qwen2")
	putStr("qwen2.block_count")
	putU32(4)
	putU32(28)
	putStr("qwen2.attention.head_count")
	putU32(4)
	putU32(28)
	putStr("qwen2.attention.head_count_kv")
	putU32(4)
	putU32(4)
	putStr("qwen2.embedding_length")
	putU32(4)
	putU32(3584)
	putStr("qwen2.context_length")
	putU32(4)
	putU32(32768)
	return b
}
