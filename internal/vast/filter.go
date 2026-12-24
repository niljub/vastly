package vast

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Filter is the hardware and host quality gate applied to live offers.
type Filter struct {
	MinVRAMMB        int
	MaxPrice         float64
	DiskGB           int
	MinComputeCap    int     // CUDA compute capability x100, e.g. 750
	MinCUDA          float64 // cuda_max_good
	MinMemBW         float64 // GB/s
	MinReliability   float64
	MinInetDownMbps  float64
	RequireVerified  bool
	CPUArch          string // empty means any; default amd64
	AllowCMP         bool
	DatacenterOnly   bool
	PreferDatacenter bool
	ExcludeMachines  map[int64]bool
	ExcludeHosts     map[int64]bool
}

func DefaultFilter(backend string) Filter {
	f := Filter{
		MinCUDA:          12.0,
		MinMemBW:         400,
		MinReliability:   0.98,
		MinInetDownMbps:  200,
		RequireVerified:  true,
		CPUArch:          "amd64",
		PreferDatacenter: true,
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
		if f.DatacenterOnly && !o.IsDatacenter() {
			continue
		}
		if f.ExcludeMachines[o.MachineID] || f.ExcludeHosts[o.HostID] {
			continue
		}
		out = append(out, o)
	}
	return out
}

const (
	conservativeCommunityMBps = 20.0
	conservativeDCMBps        = 40.0
)

// ConservativeETA ignores advertised inet_down, which live tests showed is unreliable.
func ConservativeETA(modelBytes int64, datacenter bool, measuredMBps float64) time.Duration {
	mbps := conservativeCommunityMBps
	if datacenter {
		mbps = conservativeDCMBps
	}
	if measuredMBps > 0 {
		mbps = measuredMBps
	}
	if modelBytes <= 0 || mbps <= 0 {
		return 0
	}
	sec := float64(modelBytes) / (mbps * 1_000_000)
	if sec < 1 {
		sec = 1
	}
	return time.Duration(sec * float64(time.Second))
}

// DownloadETA is kept for tests of the old advertised-speed math, but price/up use ConservativeETA.
func DownloadETA(modelBytes int64, inetDownMbps float64) time.Duration {
	return ConservativeETA(modelBytes, false, 0)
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

// RankScore mixes price and host quality. Lower is better. Advertised inet_down is ignored.
func RankScore(o Offer, modelBytes int64, measuredMBps float64) float64 {
	etaMin := ConservativeETA(modelBytes, o.IsDatacenter(), measuredMBps).Minutes()
	rel := o.ReliabilityScore()
	if rel <= 0 {
		rel = 0.9
	}
	bw := o.GPUMemBW
	if bw <= 0 {
		bw = 400
	}
	return o.DPHTotal * (1 + etaMin/30) / rel / (bw / 400)
}

type RankOpts struct {
	ModelBytes       int64
	PreferDatacenter bool
	MeasuredMBps     map[int64]float64 // keyed by machine_id, then host_id fallback
}

func measuredFor(o Offer, m map[int64]float64) float64 {
	if m == nil {
		return 0
	}
	if v := m[o.MachineID]; v > 0 {
		return v
	}
	return m[o.HostID]
}

func RankOffers(offers []Offer, opt RankOpts) []Offer {
	out := append([]Offer{}, offers...)
	sort.SliceStable(out, func(i, j int) bool {
		if opt.PreferDatacenter && out[i].IsDatacenter() != out[j].IsDatacenter() {
			return out[i].IsDatacenter()
		}
		si := RankScore(out[i], opt.ModelBytes, measuredFor(out[i], opt.MeasuredMBps))
		sj := RankScore(out[j], opt.ModelBytes, measuredFor(out[j], opt.MeasuredMBps))
		if si == sj {
			return out[i].DPHTotal < out[j].DPHTotal
		}
		return si < sj
	})
	return out
}

func BestOffer(offers []Offer, modelBytes int64) (Offer, bool) {
	return BestOfferOpts(offers, RankOpts{ModelBytes: modelBytes, PreferDatacenter: true})
}

func BestOfferOpts(offers []Offer, opt RankOpts) (Offer, bool) {
	ranked := RankOffers(offers, opt)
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
	return SummarizePricesOpts(offers, RankOpts{ModelBytes: modelBytes, PreferDatacenter: true})
}

func SummarizePricesOpts(offers []Offer, opt RankOpts) PriceRange {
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
	chosen, _ := BestOfferOpts(offers, opt)
	return PriceRange{
		Count:         len(offers),
		Cheapest:      cheapest.DPHTotal,
		Typical:       typicalPrice,
		Fastest:       fastest.DPHTotal,
		CheapestETA:   ConservativeETA(opt.ModelBytes, cheapest.IsDatacenter(), measuredFor(cheapest, opt.MeasuredMBps)),
		TypicalETA:    ConservativeETA(opt.ModelBytes, typical.IsDatacenter(), measuredFor(typical, opt.MeasuredMBps)),
		FastestETA:    ConservativeETA(opt.ModelBytes, fastest.IsDatacenter(), measuredFor(fastest, opt.MeasuredMBps)),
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
