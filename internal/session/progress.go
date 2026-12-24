package session

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/niljub/vastly/internal/sshx"
	"golang.org/x/crypto/ssh"
)

const duCommand = `bytes=0
for d in /root/.cache/huggingface /root/.cache/llama.cpp "$LLAMA_CACHE" /root/.cache/lm-studio; do
  if [ -n "$d" ] && [ -d "$d" ]; then
    n=$(du -sb "$d" 2>/dev/null | awk '{print $1}')
    if [ -n "$n" ]; then bytes=$((bytes+n)); fi
  fi
done
echo "$bytes"`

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
	if speedBps >= 500_000 { // hide speed/ETA when throughput is ~0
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
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) == 0 {
		return 0, fmt.Errorf("empty du output")
	}
	n, err := strconv.ParseInt(fields[len(fields)-1], 10, 64)
	if err != nil {
		return 0, err
	}
	return n, nil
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
	case strings.Contains(low, "apt") || strings.Contains(low, "debconf") || strings.Contains(low, "dpkg"):
		return "preparing container"
	case strings.Contains(low, "pull") || strings.Contains(low, "download") || strings.Contains(low, "extract"):
		if len(line) > 72 {
			line = line[:72]
		}
		return line
	}
	if len(line) > 72 {
		line = line[:72]
	}
	return line
}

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
