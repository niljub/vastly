package session

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/niljub/vastly/internal/sshx"
	"golang.org/x/crypto/ssh"
)

// Measure allocated blocks, not apparent size. aria2c preallocation makes
// apparent size jump to the full file immediately. /models is where llama.cpp
// GGUF shards land; HF caches hold vLLM blobs and *.incomplete files.
const duCommand = `bytes=0
for d in /models /root/.cache/huggingface /root/.cache/llama.cpp "$LLAMA_CACHE" /tmp/vastly-dl; do
  if [ -n "$d" ] && [ -d "$d" ]; then
    n=$(du -s -B1 "$d" 2>/dev/null | awk '{print $1}')
    if [ -n "$n" ]; then bytes=$((bytes+n)); fi
  fi
done
echo "$bytes"`

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

type progressPrinter struct {
	w       io.Writer
	tty     bool
	last    string
	lastLog time.Time
}

func newProgressPrinter(w io.Writer) *progressPrinter {
	return &progressPrinter{w: w, tty: writerIsTTY(w)}
}

func writerIsTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

func (p *progressPrinter) line(s string, force bool) {
	if p == nil || p.w == nil {
		return
	}
	if p.tty {
		fmt.Fprintf(p.w, "\r%-100s", s)
		p.last = s
		return
	}
	if !force && time.Since(p.lastLog) < 10*time.Second && s == p.last {
		return
	}
	fmt.Fprintln(p.w, s)
	p.last = s
	p.lastLog = time.Now()
}

func (p *progressPrinter) done() {
	if p != nil && p.tty && p.last != "" {
		fmt.Fprintln(p.w)
	}
}

func FormatProgress(phase string, downloaded, total int64, speedBps float64, eta time.Duration) string {
	if total <= 0 {
		return phase
	}
	pct := float64(downloaded) / float64(total) * 100
	if pct > 100 {
		pct = 100
	}
	line := fmt.Sprintf("%s  %.0f%%  %.1f/%.1f GB", phase, pct, gb(downloaded), gb(total))
	if speedBps >= 500_000 {
		line += fmt.Sprintf("  %.1f MB/s", speedBps/1_000_000)
		if eta > 0 {
			line += "  ETA " + formatShortETA(eta)
		}
	}
	return line
}

func gb(n int64) float64 {
	return float64(n) / 1_000_000_000
}

func formatShortETA(d time.Duration) string {
	if d < time.Minute {
		s := int(d.Seconds() + 0.5)
		if s < 1 {
			s = 1
		}
		return fmt.Sprintf("%ds", s)
	}
	m := int(d.Minutes() + 0.5)
	if m < 1 {
		m = 1
	}
	return fmt.Sprintf("%dm", m)
}

func measureDownload(ctx context.Context, client *ssh.Client) (int64, error) {
	out, err := sshx.RunContext(ctx, client, duCommand, 8*time.Second)
	if err != nil {
		return 0, err
	}
	return ParseByteCount(out)
}

func ParseByteCount(out string) (int64, error) {
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) == 0 {
		return 0, fmt.Errorf("empty du output")
	}
	return strconv.ParseInt(fields[len(fields)-1], 10, 64)
}

// AllocatedBytes sums real disk blocks under paths. Apparent size is ignored
// so preallocated sparse or aria2 files do not look complete immediately.
func AllocatedBytes(paths ...string) (int64, error) {
	var total int64
	for _, root := range paths {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if info.IsDir() {
				return nil
			}
			total += info.Size()
			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			return total, err
		}
	}
	return total, nil
}

func pullPhase(status, msg string) string {
	msg = cleanPullMsg(msg)
	if msg != "" {
		return "image: " + msg
	}
	if status == "" {
		return "image: starting"
	}
	if phase := cleanPullMsg(status); phase != "" {
		return "image: " + phase
	}
	return "image: starting"
}

func cleanPullMsg(msg string) string {
	msg = ansiRE.ReplaceAllString(msg, "")
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return ""
	}
	best := ""
	for _, raw := range strings.Split(strings.ReplaceAll(msg, "\r", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if phase := classifyPullLine(line); phase != "" {
			best = phase
		}
	}
	if best != "" {
		return best
	}
	line := msg
	if i := strings.IndexAny(msg, "\r\n"); i >= 0 {
		line = strings.TrimSpace(msg[:i])
	}
	if noisyPullLine(strings.ToLower(line)) {
		return "preparing container"
	}
	if simplePullStatus(line) {
		return line
	}
	return "starting"
}

func classifyPullLine(line string) string {
	low := strings.ToLower(line)
	switch {
	case dockerBuildLine(low):
		return "building"
	case noisyPullLine(low):
		return "preparing container"
	case strings.Contains(low, "pull complete") || strings.Contains(low, "download complete"):
		return "pulling layers"
	case strings.Contains(low, "pull") || strings.Contains(low, "download") || strings.Contains(low, "extract") || strings.Contains(low, "waiting"):
		if n, total, ok := parseLayerCount(line); ok {
			return fmt.Sprintf("pulling %d/%d layers", n, total)
		}
		return "pulling"
	}
	return ""
}

func dockerBuildLine(low string) bool {
	if strings.Contains(low, "docker") && strings.Contains(low, "#") {
		return true
	}
	if strings.HasPrefix(low, "#") && strings.Contains(low, "[") {
		return true
	}
	return strings.Contains(low, "docker build")
}

func noisyPullLine(low string) bool {
	switch {
	case strings.HasPrefix(low, "get:"), strings.HasPrefix(low, "hit:"), strings.HasPrefix(low, "ign:"), strings.HasPrefix(low, "fetched "):
		return true
	case strings.HasPrefix(low, "setting up "), strings.HasPrefix(low, "unpacking "), strings.HasPrefix(low, "preparing to unpack"):
		return true
	case strings.HasPrefix(low, "selecting previously"), strings.HasPrefix(low, "processing triggers"):
		return true
	case strings.Contains(low, "generating locales"), strings.Contains(low, "reading package"):
		return true
	case strings.Contains(low, "building dependency"), strings.Contains(low, "reading state"):
		return true
	case strings.Contains(low, "apt"), strings.Contains(low, "dpkg"), strings.Contains(low, "debconf"):
		return true
	}
	return false
}

func simplePullStatus(line string) bool {
	if line == "" || len(line) > 32 {
		return false
	}
	for _, r := range line {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == ' ' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func parseLayerCount(line string) (int, int, bool) {
	re := regexp.MustCompile(`(\d+)\s*/\s*(\d+)`)
	m := re.FindStringSubmatch(line)
	if len(m) != 3 {
		return 0, 0, false
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	if b <= 0 {
		return 0, 0, false
	}
	return a, b, true
}

type speedSample struct {
	at    time.Time
	bytes int64
}

const (
	defaultSpeedGrace  = 120 * time.Second
	defaultSpeedWindow = 90 * time.Second
	defaultSpeedEval   = 45 * time.Second
	defaultSpeedNeed   = 3
	nearlyDonePercent  = 70
	shortRemainETA     = 3 * time.Minute
)

// SpeedTracker judges download speed from a monotonic high-water mark so
// temporary byte-count dips never look like negative progress. The first
// judgment waits for a grace period after bytes start flowing, then uses a
// long sliding window and requires several consecutive slow windows.
type SpeedTracker struct {
	samples   []speedSample
	highWater int64
	total     int64
	slowHits  int
	window    time.Duration
	grace     time.Duration
	evalEvery time.Duration
	needSlow  int
	started   bool
	startedAt time.Time
	lastEval  time.Time
	lastMBps  float64
	lastWhy   string
}

func NewSpeedTrackerFor(total int64) *SpeedTracker {
	return &SpeedTracker{
		total:     total,
		window:    defaultSpeedWindow,
		grace:     defaultSpeedGrace,
		evalEvery: defaultSpeedEval,
		needSlow:  defaultSpeedNeed,
	}
}

func (s *SpeedTracker) HighWater() int64 {
	if s == nil {
		return 0
	}
	return s.highWater
}

func (s *SpeedTracker) Observe(now time.Time, bytes int64) int64 {
	if bytes > s.highWater {
		s.highWater = bytes
	}
	if !s.started {
		if s.highWater <= 1_000_000 {
			return s.highWater
		}
		s.started = true
		s.startedAt = now
	}
	s.samples = append(s.samples, speedSample{at: now, bytes: s.highWater})
	cut := now.Add(-s.window)
	i := 0
	for i < len(s.samples) && s.samples[i].at.Before(cut) {
		i++
	}
	if i > 0 {
		s.samples = s.samples[i:]
	}
	return s.highWater
}

func (s *SpeedTracker) WindowMBps() (float64, bool) {
	if len(s.samples) < 2 {
		return 0, false
	}
	first, last := s.samples[0], s.samples[len(s.samples)-1]
	dt := last.at.Sub(first.at).Seconds()
	minDT := s.window.Seconds() * 0.8
	if minDT < 25 {
		minDT = 25
	}
	if dt < minDT {
		return 0, false
	}
	delta := last.bytes - first.bytes
	if delta < 0 {
		delta = 0
	}
	mbps := float64(delta) / dt / 1_000_000
	s.lastMBps = mbps
	return mbps, true
}

func (s *SpeedTracker) remaining() int64 {
	if s.total <= s.highWater {
		return 0
	}
	return s.total - s.highWater
}

func (s *SpeedTracker) nearlyDone(mbps float64) bool {
	if s.total > 0 && s.highWater*100 >= s.total*nearlyDonePercent {
		return true
	}
	remain := s.remaining()
	if mbps > 0 && remain > 0 {
		eta := time.Duration(float64(remain) / (mbps * 1_000_000) * float64(time.Second))
		if eta > 0 && eta < shortRemainETA {
			return true
		}
	}
	return false
}

// Slow reports whether the host should be abandoned. remaining is ignored;
// the tracker uses its own high-water mark and catalog total.
func (s *SpeedTracker) Slow(minMBps float64, maxETA time.Duration, remaining int64) (bool, float64) {
	_ = remaining
	now := time.Now()
	if len(s.samples) > 0 {
		now = s.samples[len(s.samples)-1].at
	}
	trip, mbps, _ := s.Decision(now, minMBps, maxETA)
	return trip, mbps
}

func (s *SpeedTracker) Decision(now time.Time, minMBps float64, maxETA time.Duration) (bool, float64, string) {
	mbps, ok := s.WindowMBps()
	if !s.started || now.Sub(s.startedAt) < s.grace {
		return false, mbps, ""
	}
	if !ok {
		return false, s.lastMBps, ""
	}
	if s.nearlyDone(mbps) {
		s.slowHits = 0
		s.lastWhy = ""
		return false, mbps, ""
	}
	if !s.lastEval.IsZero() && now.Sub(s.lastEval) < s.evalEvery {
		return s.slowHits >= s.needSlow, mbps, s.lastWhy
	}
	s.lastEval = now

	remain := s.remaining()
	slow := minMBps > 0 && mbps < minMBps
	why := ""
	if slow {
		why = fmt.Sprintf("%.1f MB/s below %.0f MB/s", mbps, minMBps)
	} else if maxETA > 0 && mbps > 0 && remain > 0 {
		eta := time.Duration(float64(remain) / (mbps * 1_000_000) * float64(time.Second))
		if eta > maxETA {
			slow = true
			why = fmt.Sprintf("ETA %s exceeds %s at %.1f MB/s", formatShortETA(eta), formatShortETA(maxETA), mbps)
		}
	}
	if slow {
		s.slowHits++
		s.lastWhy = why
	} else {
		s.slowHits = 0
		s.lastWhy = ""
	}
	if s.slowHits >= s.needSlow {
		reason := s.lastWhy
		if reason == "" {
			reason = fmt.Sprintf("%.1f MB/s", mbps)
		}
		return true, mbps, fmt.Sprintf("%s for %d consecutive windows", reason, s.needSlow)
	}
	return false, mbps, s.lastWhy
}

const (
	defaultPullStall   = 15 * time.Minute
	defaultPullTimeout = 25 * time.Minute
)

// StallWatch detects a stuck image pull: either the status text stops changing
// or the pull runs longer than the total timeout.
type StallWatch struct {
	started    time.Time
	lastChange time.Time
	lastKey    string
	stallAfter time.Duration
	totalAfter time.Duration
}

func NewStallWatch(stallAfter, totalAfter time.Duration) *StallWatch {
	if stallAfter <= 0 {
		stallAfter = defaultPullStall
	}
	if totalAfter <= 0 {
		totalAfter = defaultPullTimeout
	}
	return &StallWatch{stallAfter: stallAfter, totalAfter: totalAfter}
}

func stallKey(status, msg string) string {
	msg = ansiRE.ReplaceAllString(msg, "")
	return strings.ToLower(strings.TrimSpace(status)) + "|" + strings.TrimSpace(msg)
}

func (w *StallWatch) Observe(now time.Time, status, msg string) (bool, string) {
	if w == nil {
		return false, ""
	}
	key := stallKey(status, msg)
	if w.started.IsZero() {
		w.started = now
		w.lastChange = now
		w.lastKey = key
		return false, ""
	}
	if key != w.lastKey {
		w.lastKey = key
		w.lastChange = now
	}
	if w.totalAfter > 0 && now.Sub(w.started) >= w.totalAfter {
		return true, fmt.Sprintf("image pull exceeded %s", w.totalAfter)
	}
	if w.stallAfter > 0 && now.Sub(w.lastChange) >= w.stallAfter {
		return true, fmt.Sprintf("no image status progress for %s", w.stallAfter)
	}
	return false, ""
}

// SlowDownload remains for the simple elapsed-average case used by older tests.
func SlowDownload(elapsed time.Duration, downloaded, total int64, minMBps float64, maxETA time.Duration) (bool, float64) {
	if elapsed < 60*time.Second || downloaded <= 0 {
		return false, 0
	}
	mbps := float64(downloaded) / elapsed.Seconds() / 1_000_000
	if minMBps > 0 && mbps < minMBps {
		return true, mbps
	}
	if maxETA > 0 && mbps > 0 && total > downloaded {
		remain := time.Duration(float64(total-downloaded) / (mbps * 1_000_000) * float64(time.Second))
		if remain > maxETA {
			return true, mbps
		}
	}
	return false, mbps
}
