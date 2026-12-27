package vast

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/niljub/vastly/internal/backend"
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
	MinRealDownMBps float64 // cached measurements, not advertised speeds
	RequireVerified bool
	CPUArch         string // empty means any; default amd64
	AllowCMP        bool
	DatacenterOnly  bool
	ExcludeMachines map[int64]bool
	ExcludeHosts    map[int64]bool
	ExcludeOffers   map[int64]bool
	VRAMUsable      float64 // fraction of GPU RAM usable; 0 means 1.0
}

func DefaultFilter(name string) Filter {
	f := Filter{
		MinCUDA:         backend.MinCUDA(name),
		MinMemBW:        400,
		MinReliability:  0.98,
		MinInetDownMbps: 200,
		RequireVerified: true,
		CPUArch:         "amd64",
	}
	if name == backend.VLLM {
		f.MinComputeCap = 750
		f.VRAMUsable = 0.90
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

func validOfferNumbers(o Offer) bool {
	for _, v := range []float64{o.GPURAM, o.GPUTotalRAM, o.DPHTotal, o.DiskSpace, o.CUDAMaxGood, o.GPUMemBW, o.ReliabilityScore(), o.InetDown} {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return o.GPURAM > 0 && o.DPHTotal > 0 && o.ReliabilityScore() <= 1
}

func FilterOffers(offers []Offer, f Filter) []Offer {
	out := make([]Offer, 0, len(offers))
	for _, o := range offers {
		if o.ID <= 0 || !o.Rentable || o.NumGPUs <= 0 || strings.TrimSpace(o.GPUName) == "" || !validOfferNumbers(o) {
			continue
		}
		// No launch plan enables tensor parallelism. Require a fit on one device.
		usable := o.GPURAM
		if o.GPUTotalRAM > 0 {
			usable = min(usable, o.GPUTotalRAM/float64(o.NumGPUs))
		}
		if f.VRAMUsable > 0 && f.VRAMUsable < 1 {
			usable *= f.VRAMUsable
		}
		if usable < float64(f.MinVRAMMB) {
			continue
		}
		if f.MaxPrice > 0 && o.DPHTotal > f.MaxPrice {
			continue
		}
		if f.DiskGB > 0 && (o.DiskSpace <= 0 || o.DiskSpace < float64(f.DiskGB)) {
			continue
		}
		if f.MinComputeCap > 0 && o.ComputeCap < f.MinComputeCap {
			continue
		}
		if f.MinCUDA > 0 && o.CUDAMaxGood < f.MinCUDA {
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
		if f.CPUArch != "" && !strings.EqualFold(o.CPUArch, f.CPUArch) {
			continue
		}
		if !f.AllowCMP && o.IsCMP() {
			continue
		}
		if f.DatacenterOnly && !o.IsDatacenter() {
			continue
		}
		if f.ExcludeOffers[o.ID] || f.ExcludeMachines[o.MachineID] || f.ExcludeHosts[o.HostID] {
			continue
		}
		out = append(out, o)
	}
	return out
}

const conservativeMBps = 20.0

// HostDownloadMBps is a conservative host-specific estimate. Advertised inet_down is not trusted.
func HostDownloadMBps(o Offer, measuredMBps float64) float64 {
	if measuredMBps > 0 {
		return measuredMBps
	}
	mbps := 12.0
	if o.IsDatacenter() {
		mbps = 28.0
	}
	bw := o.GPUMemBW
	if bw <= 0 {
		bw = 400
	}
	factor := bw / 800
	if factor < 0.6 {
		factor = 0.6
	}
	if factor > 1.8 {
		factor = 1.8
	}
	return mbps * factor
}

// ConservativeETA ignores advertised inet_down, which live tests showed is unreliable.
func ConservativeETA(modelBytes int64, measuredMBps float64) time.Duration {
	mbps := conservativeMBps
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
	return ConservativeETA(modelBytes, 0)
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
	etaMin := ConservativeETA(modelBytes, HostDownloadMBps(o, measuredMBps)).Minutes()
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
	ModelBytes   int64
	MeasuredMBps map[int64]float64 // keyed by machine_id, then host_id fallback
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
	return BestOfferOpts(offers, RankOpts{ModelBytes: modelBytes})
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
	ETALow        time.Duration
	ETAHigh       time.Duration
	CheapestOffer Offer
	TypicalOffer  Offer
	FastestOffer  Offer
	ChosenOffer   Offer
}

func SummarizePrices(offers []Offer, modelBytes int64) PriceRange {
	return SummarizePricesOpts(offers, RankOpts{ModelBytes: modelBytes})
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
	low, high := time.Duration(0), time.Duration(0)
	for _, o := range offers {
		eta := ConservativeETA(opt.ModelBytes, HostDownloadMBps(o, measuredFor(o, opt.MeasuredMBps)))
		if low == 0 || eta < low {
			low = eta
		}
		if eta > high {
			high = eta
		}
	}
	return PriceRange{
		Count:         len(offers),
		Cheapest:      cheapest.DPHTotal,
		Typical:       typicalPrice,
		Fastest:       fastest.DPHTotal,
		CheapestETA:   ConservativeETA(opt.ModelBytes, HostDownloadMBps(cheapest, measuredFor(cheapest, opt.MeasuredMBps))),
		TypicalETA:    ConservativeETA(opt.ModelBytes, HostDownloadMBps(typical, measuredFor(typical, opt.MeasuredMBps))),
		FastestETA:    ConservativeETA(opt.ModelBytes, HostDownloadMBps(fastest, measuredFor(fastest, opt.MeasuredMBps))),
		ETALow:        low,
		ETAHigh:       high,
		CheapestOffer: cheapest,
		TypicalOffer:  typical,
		FastestOffer:  fastest,
		ChosenOffer:   chosen,
	}
}

func sortFloats(a []float64) {
	sort.Float64s(a)
}

var fatalNeedles = []string{
	"engine core initialization failed",
	"cuda capability",
	"no kernel image is available",
	"out of memory",
	"outofmemoryerror",
	"cudaerrormemoryallocation",
	"failed to allocate",
	"illegal memory access",
	"failed to load model",
	"unknown model architecture",
	"no space left on device",
	"disk quota exceeded",
}

var (
	runtimeErrorRE = regexp.MustCompile(`(?i)\bruntimeerror\b`)
	oomWordRE      = regexp.MustCompile(`(?i)\boom\b`)
	enospcWordRE   = regexp.MustCompile(`(?i)\benospc\b`)
)

func IsNoSpace(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "no space left on device") ||
		enospcWordRE.MatchString(text) ||
		strings.Contains(low, "disk quota exceeded")
}

func FatalLog(text string) string {
	low := strings.ToLower(text)
	for _, n := range fatalNeedles {
		if strings.Contains(low, n) {
			return n
		}
	}
	if runtimeErrorRE.MatchString(text) {
		return "runtimeerror"
	}
	if oomWordRE.MatchString(text) {
		return "oom"
	}
	if enospcWordRE.MatchString(text) {
		return "enospc"
	}
	return ""
}
