package vast

import (
	"testing"
	"time"
)

func goodOffer(id int64, name string, price, dlperf, inet, bw float64, cap int) Offer {
	return Offer{
		ID: id, GPUName: name, GPURAM: 49152, GPUTotalRAM: 49152, GPUMemBW: bw,
		NumGPUs: 1, DPHTotal: price, DLPerf: dlperf, DiskSpace: 120,
		CUDAMaxGood: 12.9, ComputeCap: cap, CPUArch: "amd64", Verification: "verified",
		Reliability2: 0.99, InetDown: inet, Rentable: true,
	}
}

func TestFilterAndPriceRange(t *testing.T) {
	offers := []Offer{
		goodOffer(1, "RTX 4090", 0.40, 20, 800, 1000, 890),
		goodOffer(2, "A100", 0.90, 50, 1200, 1500, 800),
		{ID: 3, GPUName: "RTX 3060", GPURAM: 8192, DPHTotal: 0.10, DLPerf: 8, DiskSpace: 40, ComputeCap: 860, GPUMemBW: 360, CUDAMaxGood: 12, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 500, Rentable: true},
		goodOffer(4, "H100", 1.50, 80, 2000, 2000, 900),
		{ID: 5, GPUName: "L40S", GPURAM: 40960, GPUTotalRAM: 40960, DPHTotal: 0.70, DLPerf: 40, DiskSpace: 20, ComputeCap: 890, GPUMemBW: 864, CUDAMaxGood: 12.9, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 900, Rentable: true},
	}
	f := DefaultFilter("llamacpp")
	f.MinVRAMMB = 24000
	f.MaxPrice = 1.20
	f.DiskGB = 32
	fit := FilterOffers(offers, f)
	if len(fit) != 2 {
		t.Fatalf("got %d offers, want 2: %+v", len(fit), fit)
	}
	pr := SummarizePrices(fit, 10_000_000_000)
	if pr.Count != 2 {
		t.Fatalf("count=%d", pr.Count)
	}
	if pr.Cheapest != 0.40 {
		t.Fatalf("cheapest=%v", pr.Cheapest)
	}
	if pr.Fastest != 0.90 {
		t.Fatalf("fastest=%v", pr.Fastest)
	}
	if pr.Typical != 0.90 && pr.Typical != 0.40 {
		t.Fatalf("typical=%v", pr.Typical)
	}
}

func TestFilterRejectsBadHardware(t *testing.T) {
	f := DefaultFilter("vllm")
	f.MinVRAMMB = 16000
	f.MaxPrice = 1.20
	offers := []Offer{
		goodOffer(1, "CMP 170HX", 0.12, 10, 800, 1400, 800),
		goodOffer(2, "Tesla P40", 0.15, 8, 600, 346, 610),
		{ID: 3, GPUName: "GB10", GPURAM: 128000, GPUTotalRAM: 128000, GPUMemBW: 273, DPHTotal: 0.40, DLPerf: 20, DiskSpace: 200, CUDAMaxGood: 12.8, ComputeCap: 1200, CPUArch: "arm64", Verification: "verified", Reliability2: 0.99, InetDown: 900, Rentable: true},
		goodOffer(4, "RTX 4090", 0.45, 40, 900, 1008, 890),
	}
	fit := FilterOffers(offers, f)
	if len(fit) != 1 || fit[0].ID != 4 {
		t.Fatalf("got %+v", fit)
	}
}

func TestDefaultRankIgnoresDatacenter(t *testing.T) {
	community := goodOffer(1, "RTX 4090", 0.36, 40, 2000, 1008, 890)
	dc := goodOffer(2, "RTX 4090", 0.71, 40, 200, 1008, 890)
	dc.Datacenter = true
	best, ok := BestOffer([]Offer{community, dc}, 36_000_000_000)
	if !ok || best.ID != 1 {
		t.Fatalf("expected cheaper community host, got %+v", best)
	}
}

func TestHostETADiffersByHost(t *testing.T) {
	slow := goodOffer(1, "RTX 3090", 0.20, 20, 900, 400, 860)
	fast := goodOffer(2, "A100", 0.80, 80, 900, 1600, 800)
	fast.Datacenter = true
	a := ConservativeETA(36_000_000_000, HostDownloadMBps(slow, 0))
	b := ConservativeETA(36_000_000_000, HostDownloadMBps(fast, 0))
	if a == b {
		t.Fatalf("expected different host ETAs, both %s", a)
	}
	if HostDownloadMBps(fast, 55) != 55 {
		t.Fatal("measured speed should win")
	}
}

func TestDownloadETA(t *testing.T) {
	got := ConservativeETA(36_000_000_000, 0)
	// 36 GB at a conservative 20 MB/s is 30 minutes, not the advertised ~44s.
	if got < 29*time.Minute || got > 31*time.Minute {
		t.Fatalf("eta=%s", got)
	}
	if FormatETA(got) != "30m" {
		t.Fatalf("format=%s", FormatETA(got))
	}
}

func TestOfferBelowExactVRAMBoundaryIsRejected(t *testing.T) {
	f := DefaultFilter("llamacpp")
	f.MinVRAMMB = 1000
	f.MaxPrice = 1.20
	f.DiskGB = 32
	fitOffer := goodOffer(1, "RTX 4090", 0.40, 20, 800, 1000, 890)
	fitOffer.GPURAM, fitOffer.GPUTotalRAM = 1000, 1000
	short := goodOffer(2, "RTX 4090", 0.40, 20, 800, 1000, 890)
	short.GPURAM, short.GPUTotalRAM = 999, 999
	fit := FilterOffers([]Offer{fitOffer, short}, f)
	if len(fit) != 1 || fit[0].ID != 1 {
		t.Fatalf("%+v", fit)
	}
}

func TestFilterRejectsSparseAndUnrentable(t *testing.T) {
	f := DefaultFilter("llamacpp")
	f.MinVRAMMB = 1000
	f.MaxPrice = 1.20
	f.DiskGB = 32
	good := goodOffer(1, "RTX 4090", 0.40, 20, 800, 1000, 890)
	sparse := good
	sparse.ID = 0
	unrentable := goodOffer(2, "RTX 4090", 0.40, 20, 800, 1000, 890)
	unrentable.Rentable = false
	noVRAM := goodOffer(3, "RTX 4090", 0.40, 20, 800, 1000, 890)
	noVRAM.GPURAM, noVRAM.GPUTotalRAM = 0, 0
	noDisk := goodOffer(4, "RTX 4090", 0.40, 20, 800, 1000, 890)
	noDisk.DiskSpace = 0
	fit := FilterOffers([]Offer{good, sparse, unrentable, noVRAM, noDisk}, f)
	if len(fit) != 1 || fit[0].ID != 1 {
		t.Fatalf("%+v", fit)
	}
}

func TestVLLMUsesNinetyPercentVRAM(t *testing.T) {
	f := DefaultFilter("vllm")
	f.MinVRAMMB = 20000
	f.MaxPrice = 1.20
	f.DiskGB = 32
	offer := goodOffer(1, "RTX 4090", 0.40, 20, 800, 1000, 890)
	offer.GPURAM, offer.GPUTotalRAM = 21000, 21000 // 90% is 18900 < 20000
	fit := FilterOffers([]Offer{offer}, f)
	if len(fit) != 0 {
		t.Fatalf("expected 90%% vram check to reject, got %+v", fit)
	}
	llama := DefaultFilter("llamacpp")
	llama.MinVRAMMB = 20000
	llama.MaxPrice = 1.20
	llama.DiskGB = 32
	fit = FilterOffers([]Offer{offer}, llama)
	if len(fit) != 1 {
		t.Fatalf("llamacpp should use full VRAM, got %+v", fit)
	}
}

func TestDatacenterOnlyFilter(t *testing.T) {
	f := DefaultFilter("llamacpp")
	f.MinVRAMMB = 16000
	f.MaxPrice = 1.20
	f.DatacenterOnly = true
	community := goodOffer(1, "RTX 4090", 0.36, 40, 800, 1008, 890)
	dc := goodOffer(2, "A100", 0.60, 50, 800, 1500, 800)
	dc.HostingType = 1
	fit := FilterOffers([]Offer{community, dc}, f)
	if len(fit) != 1 || fit[0].ID != 2 {
		t.Fatalf("%+v", fit)
	}
}

func TestFatalLog(t *testing.T) {
	if FatalLog("Engine core initialization failed") == "" {
		t.Fatal("expected fatal")
	}
	if FatalLog("server listening") != "" {
		t.Fatal("false positive")
	}
	if !IsNoSpace("OSError: [Errno 28] No space left on device") {
		t.Fatal("expected ENOSPC")
	}
	if FatalLog("write failed: No space left on device") == "" {
		t.Fatal("ENOSPC should be fatal")
	}
}

func TestFatalLogOOMSignatures(t *testing.T) {
	headroom := "WARNING 12-25 14:00:00 [gpu_memory_utilization] vLLM's own use needs no headroom below 1.0"
	if hit := FatalLog(headroom); hit != "" {
		t.Fatalf("headroom warning matched %q", hit)
	}
	if FatalLog("Application startup complete.") != "" {
		t.Fatal("startup complete should not be fatal")
	}
	reals := []string{
		"CUDA out of memory. Tried to allocate 2.00 GiB",
		"torch.OutOfMemoryError: CUDA out of memory",
		"OutOfMemoryError: unable to allocate",
		"cudaErrorMemoryAllocation",
		"cudaErrorMemoryAllocation: out of memory",
		"RuntimeError: failed to allocate 1024 bytes",
		"GPU OOM while loading weights",
		"process killed: OOM",
	}
	for _, line := range reals {
		if FatalLog(line) == "" {
			t.Fatalf("expected fatal OOM for %q", line)
		}
	}
	if FatalLog("zoom connected") != "" {
		t.Fatal("oom substring inside another word should not match")
	}
	if FatalLog("RuntimeError: CUDA error") == "" {
		t.Fatal("expected RuntimeError to stay fatal")
	}
	if FatalLog("not a runtimeerrorish token") != "" {
		t.Fatal("runtimeerror substring inside another word should not match")
	}
}

func TestSummarizeEmpty(t *testing.T) {
	pr := SummarizePrices(nil, 0)
	if pr.Count != 0 {
		t.Fatal(pr)
	}
}

func TestSingleDeviceFitAndMissingCapacity(t *testing.T) {
	f := DefaultFilter("vllm")
	f.MinVRAMMB = 16174
	f.MaxPrice = 1.20
	f.DiskGB = 56
	good := goodOffer(1, "gpu", 0.55, 20, 800, 1000, 890)
	good.NumGPUs = 2
	good.GPURAM = 17972
	good.GPUTotalRAM = 2 * good.GPURAM
	if fit := FilterOffers([]Offer{good}, f); len(fit) != 1 {
		t.Fatal("single GPU fits with 90% utilization")
	}
	for i, mutate := range []func(*Offer){
		func(o *Offer) { o.GPURAM = 16384; o.GPUTotalRAM = 32768 },
		func(o *Offer) { o.GPURAM = 17971; o.GPUTotalRAM = 2 * o.GPURAM },
		func(o *Offer) { o.NumGPUs = 0 }, func(o *Offer) { o.GPURAM = 0 },
		func(o *Offer) { o.CUDAMaxGood = 0 }, func(o *Offer) { o.CPUArch = "" },
		func(o *Offer) { o.GPUName = "" }, func(o *Offer) { o.GPUTotalRAM = 12000 },
	} {
		bad := good
		mutate(&bad)
		if fit := FilterOffers([]Offer{bad}, f); len(fit) != 0 {
			t.Errorf("accepted case %d: %+v", i, bad)
		}
	}
}

func TestPriceSummaryCarriesActualDCMarkers(t *testing.T) {
	cheap := goodOffer(1, "gpu", .10, 1, 800, 1200, 850)
	mid := goodOffer(2, "gpu", .40, 2, 800, 800, 850)
	mid.Datacenter = true
	fast := goodOffer(3, "gpu", .90, 30, 800, 800, 850)
	fast.Datacenter = true
	pr := SummarizePrices([]Offer{fast, cheap, mid}, 9_800_000_000)
	if pr.ChosenOffer.ID != cheap.ID || pr.TypicalOffer.ID != mid.ID || pr.FastestOffer.ID != fast.ID || !pr.TypicalOffer.IsDatacenter() || !pr.FastestOffer.IsDatacenter() {
		t.Fatalf("%+v", pr)
	}
}

// The pinned images refuse to start on an older CUDA driver, after billing began.
func TestDefaultFilterMeetsImageCUDA(t *testing.T) {
	for _, tc := range []struct {
		backend string
		cuda    float64
		want    int
	}{
		{"vllm", 12.8, 0}, {"vllm", 12.9, 1}, {"vllm", 13.0, 1},
		{"llamacpp", 12.4, 0}, {"llamacpp", 12.7, 0}, {"llamacpp", 12.8, 1},
	} {
		o := goodOffer(1, "L40S", 0.5, 35, 800, 864, 890)
		o.CUDAMaxGood = tc.cuda
		f := DefaultFilter(tc.backend)
		f.MaxPrice, f.MinVRAMMB, f.DiskGB = 1.2, 16000, 40
		if got := FilterOffers([]Offer{o}, f); len(got) != tc.want {
			t.Errorf("%s with CUDA %.1f: %d offers, want %d", tc.backend, tc.cuda, len(got), tc.want)
		}
	}
}
