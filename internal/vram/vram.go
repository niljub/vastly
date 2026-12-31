package vram

import (
	"fmt"
	"math"
	"strings"
)

const (
	overheadBytes = 1536 * 1024 * 1024 // CUDA context, activations, fragmentation
	kvElemBytes   = 2                  // fp16/bf16 KV cache
)

type Estimate struct {
	WeightBytes int64
	KVBytes     int64
	TotalBytes  int64
	TotalMB     int
}

func DTypeBytes(dtype string) int {
	switch strings.ToUpper(strings.TrimSpace(dtype)) {
	case "F64", "FP64", "FLOAT64":
		return 8
	case "F32", "FP32", "FLOAT32":
		return 4
	case "F16", "FP16", "FLOAT16", "BF16", "BFLOAT16":
		return 2
	case "F8", "FP8", "F8_E4M3", "F8_E5M2", "INT8", "I8":
		return 1
	default:
		return 2
	}
}

func KVCacheBytes(layers, kvHeads, headDim, context int) int64 {
	if layers <= 0 || kvHeads <= 0 || headDim <= 0 || context <= 0 {
		return 0
	}
	return int64(2) * int64(layers) * int64(kvHeads) * int64(headDim) * int64(context) * int64(kvElemBytes)
}

func FromSafetensors(paramCount int64, dtype string, layers, kvHeads, headDim, context int) Estimate {
	weights := paramCount * int64(DTypeBytes(dtype))
	return finish(weights, KVCacheBytes(layers, kvHeads, headDim, context))
}

func FromGGUF(fileBytes int64, layers, kvHeads, headDim, context int) Estimate {
	return finish(fileBytes, KVCacheBytes(layers, kvHeads, headDim, context))
}

func finish(weights, kv int64) Estimate {
	total := weights + kv + overheadBytes
	mb := int(math.Ceil(float64(total) / (1024 * 1024)))
	return Estimate{WeightBytes: weights, KVBytes: kv, TotalBytes: total, TotalMB: mb}
}

func FormatGB(n int64) string {
	return fmt.Sprintf("%.1f GB", float64(n)/(1000*1000*1000))
}

// ValidateFit rejects unknown dimensions and arithmetic overflow before any
// estimate is converted to a GPU or disk requirement.
func ValidateFit(weights, params int64, dtype string, layers, heads, dim, ctx int) error {
	if weights <= 0 || params < 0 || params > math.MaxInt64/int64(DTypeBytes(dtype)) {
		return fmt.Errorf("invalid or overflowing weight size")
	}
	weights = max(weights, params*int64(DTypeBytes(dtype)))
	if weights > math.MaxInt64-overheadBytes {
		return fmt.Errorf("weight size overflows memory estimate")
	}
	kv := int64(2 * kvElemBytes)
	for _, n := range []int{layers, heads, dim, ctx} {
		if n <= 0 || int64(n) > math.MaxInt64/kv {
			return fmt.Errorf("missing or overflowing layer, head or context dimensions")
		}
		kv *= int64(n)
	}
	if weights > math.MaxInt64-overheadBytes-kv {
		return fmt.Errorf("total memory estimate overflows")
	}
	return nil
}
