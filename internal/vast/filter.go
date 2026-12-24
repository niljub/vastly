package vast

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Filter is the hardware and host quality gate applied to live offers.
type Filter struct {
	MinVRAMMB       int
	MaxPrice        float64
	DiskGB          int
	MinComputeCap   int     // CUDA compute capability x100, e.g. 750
	MinCUDA         float64 // cuda_max_good
	MinMemBW        float64 // GB/s
	MinReliability  float64
	MinInetDownMbps float64
	RequireVerified bool
	CPUArch         string // empty means any; default amd64
	AllowCMP        bool
}

func DefaultFilter(backend string) Filter {
	f := Filter{
		MinCUDA:         12.0,
		MinMemBW:        400,
		MinReliability:  0.98,
		MinInetDownMbps: 200,
		RequireVerified: true,
		CPUArch:         "amd64",
	}
	if backend == "vllm" {
		f.MinComputeCap = 750
	} else {
		f.MinComputeCap = 700
	}
	return f
}

func (o Offer) ReliabilityScore() float64 {
	if o.Reliability2 > 0 {
		return o.Reliability2
	}
	return o.Reliability
}

func (o Offer) IsCMP() bool {
	return strings.Contains(strings.ToUpper(o.GPUName), "CMP")
}

func FilterOffers(offers []Offer, f Filter) []Offer {
	out := make([]Offer, 0, len(offers))
	for _, o := range offers {
		if o.VRAMMB() > 0 && f.MinVRAMMB > 0 && o.VRAMMB() < float64(f.MinVRAMMB) {
			continue
		}
		if o.DPHTotal <= 0 || (f.MaxPrice > 0 && o.DPHTotal > f.MaxPrice) {
			continue
		}
		if f.DiskGB > 0 && o.DiskSpace > 0 && o.DiskSpace < float64(f.DiskGB) {
			continue
		}
		if f.MinComputeCap > 0 && o.ComputeCap < f.MinComputeCap {
			continue
		}
		if f.MinCUDA > 0 && o.CUDAMaxGood > 0 && o.CUDAMaxGood < f.MinCUDA {
			continue
		}
		if f.MinMemBW > 0 && o.GPUMemBW < f.MinMemBW {
			continue
		}
		if f.MinReliability > 0 && o.ReliabilityScore() < f.MinReliability {
			continue
		}
		if f.MinInetDownMbps > 0 && o.InetDown < f.MinInetDownMbps {
			continue
		}
		if f.RequireVerified && !strings.EqualFold(o.Verification, "verified") {
			continue
		}
		if f.CPUArch != "" && o.CPUArch != "" && !strings.EqualFold(o.CPUArch, f.CPUArch) {
			continue
		}
		if !f.AllowCMP && o.IsCMP() {
			continue
		}
		out = append(out, o)
	}
	return out
}

// DownloadETA estimates model download time from size and inet_down (Mb/s).
func DownloadETA(modelBytes int64, inetDownMbps float64) time.Duration {
	if modelBytes <= 0 || inetDownMbps <= 0 {
		return 0
	}
	bytesPerSec := inetDownMbps * 1_000_000 / 8
	sec := float64(modelBytes) / bytesPerSec
	if sec < 1 {
		sec = 1
	}
	return time.Duration(sec * float64(time.Second))
}

func FormatETA(d time.Duration) string {
	if d <= 0 {
		return "unknown"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()+0.5))
	}
	m := int(d.Minutes() + 0.5)
	if m < 1 {
		m = 1
	}
	return fmt.Sprintf("%dm", m)
}

// RankScore mixes price with download speed and host quality. Lower is better.
func RankScore(o Offer, modelBytes int64) float64 {
	etaMin := DownloadETA(modelBytes, o.InetDown).Minutes()
	rel := o.ReliabilityScore()
	if rel <= 0 {
		rel = 0.9
	}
	bw := o.GPUMemBW
	if bw <= 0 {
		bw = 400
	}
	// Waiting for a slow download is treated as extra billed time.
	return o.DPHTotal * (1 + etaMin/20) / rel / (bw / 400)
}

func RankOffers(offers []Offer, modelBytes int64) []Offer {
	out := append([]Offer{}, offers...)
	sort.SliceStable(out, func(i, j int) bool {
		si, sj := RankScore(out[i], modelBytes), RankScore(out[j], modelBytes)
		if si == sj {
			return out[i].DPHTotal < out[j].DPHTotal
		}
		return si < sj
	})
	return out
}

func BestOffer(offers []Offer, modelBytes int64) (Offer, bool) {
	ranked := RankOffers(offers, modelBytes)
	if len(ranked) == 0 {
		return Offer{}, false
	}
	return ranked[0], true
}

type PriceRange struct {
	Count         int
	Cheapest      float64
	Typical       float64
	Fastest       float64
	CheapestETA   time.Duration
	TypicalETA    time.Duration
	FastestETA    time.Duration
	CheapestOffer Offer
	ChosenOffer   Offer
}

func SummarizePrices(offers []Offer, modelBytes int64) PriceRange {
	if len(offers) == 0 {
		return PriceRange{}
	}
	prices := make([]float64, len(offers))
	cheapest := offers[0]
	fastest := offers[0]
	for i, o := range offers {
		prices[i] = o.DPHTotal
		if o.DPHTotal < cheapest.DPHTotal {
			cheapest = o
		}
		if o.DLPerf > fastest.DLPerf || (o.DLPerf == fastest.DLPerf && o.DPHTotal < fastest.DPHTotal) {
			fastest = o
		}
	}
	sortFloats(prices)
	typicalPrice := prices[len(prices)/2]
	typical := cheapest
	for _, o := range offers {
		if o.DPHTotal == typicalPrice {
			typical = o
			break
		}
	}
	chosen, _ := BestOffer(offers, modelBytes)
	return PriceRange{
		Count:         len(offers),
		Cheapest:      cheapest.DPHTotal,
		Typical:       typicalPrice,
		Fastest:       fastest.DPHTotal,
		CheapestETA:   DownloadETA(modelBytes, cheapest.InetDown),
		TypicalETA:    DownloadETA(modelBytes, typical.InetDown),
		FastestETA:    DownloadETA(modelBytes, fastest.InetDown),
		CheapestOffer: cheapest,
		ChosenOffer:   chosen,
	}
}

func sortFloats(a []float64) {
	sort.Float64s(a)
}

var fatalNeedles = []string{
	"engine core initialization failed",
	"runtimeerror",
	"cuda capability",
	"no kernel image is available",
	"out of memory",
	"cuda out of memory",
	"oom",
	"illegal memory access",
	"failed to load model",
	"unknown model architecture",
	"no space left on device",
	"enospc",
	"disk quota exceeded",
}

func IsNoSpace(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "no space left on device") ||
		strings.Contains(low, "enospc") ||
		strings.Contains(low, "disk quota exceeded")
}

func FatalLog(text string) string {
	low := strings.ToLower(text)
	for _, n := range fatalNeedles {
		if strings.Contains(low, n) {
			return n
		}
	}
	return ""
}
