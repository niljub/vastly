package vast

import "testing"

func TestFilterAndPriceRange(t *testing.T) {
	offers := []Offer{
		{ID: 1, GPURAM: 24576, DPHTotal: 0.40, DLPerf: 20, DiskSpace: 80},
		{ID: 2, GPURAM: 49152, DPHTotal: 0.90, DLPerf: 50, DiskSpace: 120},
		{ID: 3, GPURAM: 8192, DPHTotal: 0.10, DLPerf: 8, DiskSpace: 40},
		{ID: 4, GPURAM: 49152, DPHTotal: 1.50, DLPerf: 80, DiskSpace: 120},
		{ID: 5, GPURAM: 40960, DPHTotal: 0.70, DLPerf: 40, DiskSpace: 20},
	}
	fit := FilterOffers(offers, 24000, 1.20, 32)
	if len(fit) != 2 {
		t.Fatalf("got %d offers, want 2: %+v", len(fit), fit)
	}
	pr := SummarizePrices(fit)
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
	best, ok := Cheapest(fit)
	if !ok || best.ID != 1 {
		t.Fatalf("cheapest offer %+v", best)
	}
}

func TestSummarizeEmpty(t *testing.T) {
	pr := SummarizePrices(nil)
	if pr.Count != 0 {
		t.Fatal(pr)
	}
}
