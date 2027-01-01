package session

import (
	"math"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/vast"
)

func TestSelectionIntegrity(t *testing.T) {
	a := vast.Offer{ID: 7, MachineID: 1, HostID: 2, DPHTotal: .1, GPUName: "GPU\x1b[2J", NumGPUs: 1}
	l := listing{offers: []vast.Offer{a}}
	row := l.rows(time.Hour)[0]
	if !math.IsNaN(row.Total) || !math.IsNaN(row.Download) || row.ETA != 0 || row.GPU != "GPU\\x1b[2J" {
		t.Fatal(row)
	}
	if err := l.revalidate(a); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*vast.Offer){
		func(o *vast.Offer) { o.ID++ }, func(o *vast.Offer) { o.MachineID++ }, func(o *vast.Offer) { o.HostID = 0 }, func(o *vast.Offer) { o.DPHTotal -= .01 }, func(o *vast.Offer) { o.NumGPUs++ }, func(o *vast.Offer) { o.InetDownCost = new(vast.Rate) },
	} {
		b := a
		mutate(&b)
		l.offers[0] = b
		if l.revalidate(a) == nil {
			t.Fatalf("accepted changed offer: %+v", b)
		}
	}
	l.offers = []vast.Offer{a, a}
	if l.revalidate(a) == nil {
		t.Fatal("accepted duplicate ID")
	}
}
