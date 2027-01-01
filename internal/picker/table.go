// Package picker compares display-only quotes. It has no provider or lease access.
package picker

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

type Row struct {
	ID                             int64
	GPU                            string
	Count                          int
	VRAMMB, Reliability            float64
	DC                             bool
	Hourly, PerGB, Download, Total float64 // NaN means unavailable
	ETA                            time.Duration
}

func Price(n float64) float64 {
	if n < 0 || math.IsInf(n, 0) {
		return math.NaN()
	}
	return n
}

func DownloadCost(perGB float64, size int64) float64 {
	if size <= 0 {
		return math.NaN()
	}
	return Price(perGB * float64(size) / 1e9)
}

func (r Row) SessionCost(usable time.Duration) float64 {
	if r.ETA <= 0 || usable <= 0 || r.Hourly <= 0 {
		return math.NaN()
	}
	return Price(r.Hourly*(r.ETA.Hours()+usable.Hours()) + Price(r.Download))
}

type table struct {
	rows       []Row
	cursor     int
	sortKey    byte
	descending bool
	widths     [10]int
	summary    string
}

func (r Row) value(key byte) float64 {
	switch key {
	case 'h':
		return r.Hourly
	case 'd':
		return r.Download
	case 'e':
		if r.ETA <= 0 {
			return math.NaN()
		}
		return float64(r.ETA)
	default:
		return r.Total
	}
}

func (t *table) order(key byte) {
	var selected int64
	if t.sortKey != 0 {
		selected = t.rows[t.cursor].ID
	}
	t.descending = t.sortKey == key && !t.descending
	t.sortKey = key
	slices.SortFunc(t.rows, func(a, b Row) int {
		x, y := a.value(key), b.value(key)
		if math.IsNaN(x) != math.IsNaN(y) {
			if math.IsNaN(x) {
				return 1
			}
			return -1
		}
		if n := cmp.Compare(x, y); n != 0 {
			if t.descending {
				return -n
			}
			return n
		}
		return cmp.Compare(a.ID, b.ID)
	})
	for i, r := range t.rows {
		if r.ID == selected {
			t.cursor = i
		}
	}
}

func money(n float64) string {
	if math.IsNaN(n) {
		return "unknown"
	}
	return fmt.Sprintf("%.5g", n)
}

func (r Row) fields() []string {
	eta := "unknown"
	if r.ETA > 0 {
		eta = r.ETA.Round(time.Second).String()
	}
	dc := "no"
	if r.DC {
		dc = "yes"
	}
	return []string{fmt.Sprint(r.ID), fmt.Sprintf("%dx %s", r.Count, r.GPU), fmt.Sprintf("%.0f", r.VRAMMB), money(r.Hourly), money(r.PerGB), money(r.Download), eta, dc, fmt.Sprintf("%.2f%%", 100*r.Reliability), money(r.Total)}
}

var headers = []string{"Offer", "GPU", "MB/GPU", "$/hr", "$/GB", "Model $", "ETA", "DC", "Reliable", "Total $"}

func (t *table) heading() string {
	direction := "ascending"
	if t.descending {
		direction = "descending"
	}
	return fmt.Sprintf("Sort by %s (%s)   h hourly   d download   e ETA   t total", map[byte]string{'h': "hourly", 'd': "download", 'e': "ETA", 't': "total"}[t.sortKey], direction)
}

func (t *table) plain() string {
	var b strings.Builder
	fmt.Fprintln(&b, t.heading())
	for _, r := range t.rows {
		for i, v := range r.fields() {
			fmt.Fprintf(&b, "%s %s  ", headers[i], v)
			if i == 4 {
				b.WriteString("\n  ")
			}
		}
		b.WriteByte('\n')
	}
	b.WriteString("Offer ID, sort key or q to cancel, then Enter > ")
	return b.String()
}

// Size to the data so no quote or GPU name gets truncated.
func (t *table) fits(width, height int) bool {
	if t.widths[0] == 0 {
		for i, h := range headers {
			t.widths[i] = len(h)
		}
		for _, r := range t.rows {
			for i, v := range r.fields() {
				t.widths[i] = max(t.widths[i], len(v))
			}
		}
	}
	needed := 2
	for _, n := range t.widths {
		needed += n + 1
	}
	return width > max(needed, 80, len(t.summary)) && height >= 8
}

func (t *table) screen(width, height int) string {
	var b strings.Builder
	b.WriteString("\x1b[H\x1b[2J")
	if !t.fits(width, height) {
		// After a resize, keep the selection on the first line. Leave the
		// last column unused to avoid automatic wrapping and scrolling.
		r := t.rows[t.cursor]
		fields := r.fields()
		lines := []string{
			fmt.Sprintf("Offer %d  (%d/%d)", r.ID, t.cursor+1, len(t.rows)),
			fmt.Sprintf("Total $%s  $%s/hr", fields[9], fields[3]),
			fmt.Sprintf("Model $%s  ETA %s", fields[5], fields[6]),
			fields[1] + "  " + fields[2] + " MB/GPU",
			"j/k move  Enter review  Esc/q cancel",
		}
		limit := max(0, width-1)
		if len(lines[0]) > limit {
			lines[0] = fields[0]
		}
		for i, line := range lines[:min(len(lines), max(0, height))] {
			if i > 0 {
				b.WriteString("\r\n")
			}
			if len(line) > limit {
				line = strings.Repeat(".", min(3, limit))
			}
			b.WriteString(line)
		}
		return b.String()
	}
	b.WriteString(t.summary + "\r\n")
	fmt.Fprintf(&b, "%s\r\n", t.heading())
	line := func(prefix string, fields []string) {
		b.WriteString(prefix)
		for i, v := range fields {
			fmt.Fprintf(&b, "%*s ", t.widths[i], v)
		}
		b.WriteString("\r\n")
	}
	line("  ", headers)
	page := height - 6
	start := t.cursor / page * page
	for i := start; i < min(start+page, len(t.rows)); i++ {
		prefix := "  "
		if i == t.cursor {
			prefix = "> "
		}
		line(prefix, t.rows[i].fields())
	}
	fmt.Fprintf(&b, "\r\n%d/%d   j/k or arrows move   Enter review   Esc/q cancel", t.cursor+1, len(t.rows))
	return b.String()
}
