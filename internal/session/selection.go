package session

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/niljub/vastly/internal/picker"
	"github.com/niljub/vastly/internal/vast"
)

func displayGPU(name string) string {
	quoted := strconv.QuoteToASCII(name)
	return quoted[1 : len(quoted)-1]
}

func bandwidth(o vast.Offer) float64 {
	if o.InetDownCost == nil {
		return math.NaN()
	}
	return picker.Price(float64(*o.InetDownCost))
}

func (l listing) rows(usable time.Duration) []picker.Row {
	rows := make([]picker.Row, 0, len(l.offers))
	for _, o := range l.offers {
		rate := bandwidth(o)
		r := picker.Row{
			ID: o.ID, GPU: displayGPU(o.GPUName), Count: o.NumGPUs, VRAMMB: o.GPURAM,
			Reliability: o.ReliabilityScore(), DC: o.IsDatacenter(), Hourly: o.DPHTotal,
			PerGB: rate, Download: picker.DownloadCost(rate, l.rank.ModelBytes), ETA: l.rank.ETA(o),
		}
		r.Total = r.SessionCost(usable)
		rows = append(rows, r)
	}
	return rows
}

func (l listing) lookup(id int64) (vast.Offer, error) {
	var found vast.Offer
	for _, o := range l.offers {
		if o.ID != id {
			continue
		}
		if found.ID != 0 {
			return vast.Offer{}, fmt.Errorf("ambiguous offer %d", id)
		}
		found = o
	}
	if found.ID <= 0 || found.MachineID <= 0 || found.HostID <= 0 {
		return vast.Offer{}, fmt.Errorf("offer %d unavailable or missing host identity; choose again", id)
	}
	return found, nil
}

func (l listing) revalidate(old vast.Offer) error {
	o, err := l.lookup(old.ID)
	if err != nil {
		return err
	}
	a, b := bandwidth(o), bandwidth(old)
	if o.MachineID != old.MachineID || o.HostID != old.HostID ||
		o.NumGPUs != old.NumGPUs || o.GPUName != old.GPUName || o.GPURAM != old.GPURAM ||
		o.GPUTotalRAM != old.GPUTotalRAM || o.IsDatacenter() != old.IsDatacenter() ||
		o.DPHTotal != old.DPHTotal || (a != b && !(math.IsNaN(a) && math.IsNaN(b))) {
		return fmt.Errorf("offer %d identity or quote changed; choose again", old.ID)
	}
	return nil
}
