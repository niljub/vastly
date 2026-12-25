package session

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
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

func measureDownload(client *ssh.Client) (int64, error) {
	out, err := sshx.Run(client, duCommand, 8*time.Second)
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
			st, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				total += info.Size()
				return nil
			}
			total += st.Blocks * 512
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
	return "image: " + status
}

func cleanPullMsg(msg string) string {
	msg = ansiRE.ReplaceAllString(msg, "")
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return ""
	}
	line := msg
	if i := strings.IndexAny(msg, "\r\n"); i >= 0 {
		line = strings.TrimSpace(msg[:i])
	}
	low := strings.ToLower(line)
	switch {
	case strings.Contains(low, "generating locales") || strings.Contains(low, "apt") || strings.Contains(low, "debconf") || strings.Contains(low, "dpkg") || strings.HasPrefix(low, "get:"):
		return "preparing container"
	case strings.Contains(low, "docker") && strings.Contains(low, "#"):
		return "building"
	case strings.Contains(low, "pull complete") || strings.Contains(low, "download complete"):
		return "pulling layers"
	case strings.Contains(low, "pull") || strings.Contains(low, "download") || strings.Contains(low, "extract") || strings.Contains(low, "waiting"):
		if n, total, ok := parseLayerCount(line); ok {
			return fmt.Sprintf("pulling %d/%d layers", n, total)
		}
		return "pulling"
	}
	if len(line) > 48 {
		line = line[:48]
	}
	return line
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

// SpeedTracker ignores ramp-up before the first bytes, then judges speed on a
// sliding window and requires several slow samples before declaring failure.
type SpeedTracker struct {
	samples  []speedSample
	slowHits int
	window   time.Duration
	needSlow int
	started  bool
}

func NewSpeedTracker() *SpeedTracker {
	return &SpeedTracker{window: 40 * time.Second, needSlow: 3}
}

func (s *SpeedTracker) Observe(now time.Time, bytes int64) {
	if bytes <= 1_000_000 && !s.started {
		return
	}
	s.started = true
	s.samples = append(s.samples, speedSample{at: now, bytes: bytes})
	cut := now.Add(-s.window)
	i := 0
	for i < len(s.samples) && s.samples[i].at.Before(cut) {
		i++
	}
	if i > 0 {
		s.samples = s.samples[i:]
	}
}

func (s *SpeedTracker) WindowMBps() (float64, bool) {
	if len(s.samples) < 2 {
		return 0, false
	}
	first, last := s.samples[0], s.samples[len(s.samples)-1]
	dt := last.at.Sub(first.at).Seconds()
	if dt < 25 {
		return 0, false
	}
	delta := last.bytes - first.bytes
	if delta < 0 {
		delta = 0
	}
	return float64(delta) / dt / 1_000_000, true
}

func (s *SpeedTracker) Slow(minMBps float64, maxETA time.Duration, remaining int64) (bool, float64) {
	mbps, ok := s.WindowMBps()
	if !ok {
		return false, 0
	}
	slow := minMBps > 0 && mbps < minMBps
	if !slow && maxETA > 0 && mbps > 0 && remaining > 0 {
		eta := time.Duration(float64(remaining) / (mbps * 1_000_000) * float64(time.Second))
		slow = eta > maxETA
	}
	if slow {
		s.slowHits++
	} else {
		s.slowHits = 0
	}
	return s.slowHits >= s.needSlow, mbps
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
