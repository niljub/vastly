package vram

import "testing"

func TestSafetensorsEstimate(t *testing.T) {
	est := FromSafetensors(7_615_616_512, "BF16", 28, 4, 128, 8192)
	if est.WeightBytes != 7_615_616_512*2 {
		t.Fatalf("weights=%d", est.WeightBytes)
	}
	wantKV := KVCacheBytes(28, 4, 128, 8192)
	if est.KVBytes != wantKV {
		t.Fatalf("kv=%d want %d", est.KVBytes, wantKV)
	}
	if est.TotalMB < 15000 {
		t.Fatalf("total MB too small: %d", est.TotalMB)
	}
}

func TestGGUFEstimateUsesFileSize(t *testing.T) {
	file := int64(36_239_364_384)
	est := FromGGUF(file, 41, 2, 256, 8192)
	if est.WeightBytes != file {
		t.Fatalf("weights=%d", est.WeightBytes)
	}
	if est.TotalBytes <= file {
		t.Fatalf("expected kv+overhead on top of file size")
	}
}

func TestMixedWeightsRejectEightGiBAndHonorBoundary(t *testing.T) {
	weights := int64(9_800_000_000)
	est := FromGGUF(weights, 0, 0, 0, 8192)
	if est.WeightBytes != weights {
		t.Fatalf("weights=%d", est.WeightBytes)
	}
	if est.TotalMB <= 8192 {
		t.Fatalf("9.8 GB plus overhead must exceed 8 GiB, got %d MB", est.TotalMB)
	}
	exact := FromGGUF(weights, 1, 1, 1, 1)
	if exact.TotalMB < 1 {
		t.Fatal(exact.TotalMB)
	}
}

func TestDTypeBytes(t *testing.T) {
	if DTypeBytes("BF16") != 2 || DTypeBytes("F32") != 4 || DTypeBytes("FP8") != 1 {
		t.Fatal("dtype sizes")
	}
}

func TestValidateFitRejectsUnknownAndOverflow(t *testing.T) {
	const huge = 1 << 62
	for _, in := range []struct {
		bytes, params           int64
		layers, heads, dim, ctx int
	}{
		{0, 0, 1, 1, 1, 1}, {1, 0, 0, 1, 1, 1}, {1, 0, 1, 1, 0, 1}, {1, 0, 1, 1, 1, -1},
		{1, huge, 1, 1, 1, 1}, {1, 0, 1 << 30, 1 << 30, 8, 2}, {1<<63 - 1, 0, 1, 1, 1, 1},
	} {
		if err := ValidateFit(in.bytes, in.params, "BF16", in.layers, in.heads, in.dim, in.ctx); err == nil {
			t.Errorf("accepted %+v", in)
		}
	}
	if err := ValidateFit(9_800_000_000, 1, "BF16", 28, 4, 128, 8192); err != nil {
		t.Fatal(err)
	}
}
