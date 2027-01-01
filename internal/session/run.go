package session

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/niljub/vastly/internal/backend"
	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/config"
	"github.com/niljub/vastly/internal/envfile"
	"github.com/niljub/vastly/internal/hf"
	"github.com/niljub/vastly/internal/launch"
	"github.com/niljub/vastly/internal/picker"
	"github.com/niljub/vastly/internal/sshx"
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vram"
	"golang.org/x/crypto/ssh"
)

// The container watchdog allows about 15 minutes without a heartbeat.
var heartbeatEvery = 30 * time.Second

// How long one host may take to accept SSH after Vast reports it running.
var sshReadyTimeout = 3 * time.Minute

type Runtime struct {
	Vast       *vast.Client
	Stdout     io.Writer
	Stderr     io.Writer
	Stdin      io.Reader
	ConfirmAll func([]int64) error
	Interrupt  <-chan struct{} // optional test hook; nil uses OS signals only
}

type activeLease struct {
	owner       string
	interrupted atomic.Bool
	ctx         context.Context
	record      *State // only the foreground owner mutates the journal
}

type retryOfferError struct {
	opt UpOptions
}

func (e retryOfferError) Error() string { return "retry next offer" }

func (rt *Runtime) out() io.Writer {
	if rt.Stdout != nil {
		return rt.Stdout
	}
	return os.Stdout
}

func (rt *Runtime) err() io.Writer {
	if rt.Stderr != nil {
		return rt.Stderr
	}
	return os.Stderr
}

func (rt *Runtime) in() io.Reader {
	if rt.Stdin != nil {
		return rt.Stdin
	}
	return os.Stdin
}

func EstimateVRAM(m catalog.Model, context int) vram.Estimate {
	if context <= 0 {
		context = m.DefaultContext
	}
	if context <= 0 {
		context = config.DefaultContext
	}
	fileBytes := m.FileBytes
	if m.Backend == backend.VLLM && m.ParamCount > 0 {
		est := vram.FromSafetensors(m.ParamCount, m.DType, m.Layers, m.KVHeads, m.HeadDim, context)
		if fileBytes > est.WeightBytes {
			return vram.FromGGUF(fileBytes, m.Layers, m.KVHeads, m.HeadDim, context)
		}
		return est
	}
	return vram.FromGGUF(fileBytes, m.Layers, m.KVHeads, m.HeadDim, context)
}

func RequireWeightSize(m catalog.Model) error {
	if m.Backend == backend.VLLM && m.ParamCount > 0 {
		return nil
	}
	if m.FileBytes > 0 {
		return nil
	}
	return fmt.Errorf("unknown weight size for %s; refusing to price or rent", m.Name)
}

func ContextFor(m catalog.Model, override int) int {
	ctx := override
	if ctx <= 0 {
		ctx = m.DefaultContext
	}
	if ctx <= 0 {
		ctx = config.DefaultContext
	}
	if m.MaxContext > 0 && ctx > m.MaxContext {
		ctx = m.MaxContext
	}
	return ctx
}

type listing struct {
	offers []vast.Offer
	rank   vast.RankOpts
}

func (rt *Runtime) Price(m catalog.Model, context int, f vast.Filter) (vast.PriceRange, vram.Estimate, error) {
	list, est, err := rt.search(m, context, f)
	return vast.SummarizePricesOpts(list.offers, list.rank), est, err
}

func (rt *Runtime) search(m catalog.Model, context int, f vast.Filter) (listing, vram.Estimate, error) {
	if err := RequireWeightSize(m); err != nil {
		return listing{}, vram.Estimate{}, err
	}
	ctx := ContextFor(m, context)
	est := EstimateVRAM(m, ctx)
	f.MinVRAMMB = est.TotalMB
	if m.Backend == backend.VLLM {
		f.VRAMUsable = 0.90
	}
	if f.DiskGB <= 0 {
		f.DiskGB = launch.DiskGB(m)
	}
	if !validRate(f.MaxPrice) {
		return listing{}, est, fmt.Errorf("max price must be finite and positive")
	}
	if f.MinRealDownMBps <= 0 {
		f.MinRealDownMBps = 30
	}
	slowM, slowH, measured := SlowHostIDs(f.MinRealDownMBps)
	maps.Copy(slowM, f.ExcludeMachines)
	maps.Copy(slowH, f.ExcludeHosts)
	f.ExcludeMachines, f.ExcludeHosts = slowM, slowH
	offers, err := rt.Vast.SearchOffers(f)
	if err != nil {
		return listing{}, est, err
	}
	offers = vast.FilterOffers(offers, f)
	return listing{offers: offers, rank: vast.RankOpts{ModelBytes: catalog.DownloadBytes(m), MeasuredMBps: measured}}, est, nil
}

func PrintPrice(w io.Writer, m catalog.Model, est vram.Estimate, pr vast.PriceRange, maxPrice float64, diskGB int) {
	fmt.Fprintf(w, "model:     %s (%s)\n", m.Name, m.Repo)
	fmt.Fprintf(w, "backend:   %s\n", m.Backend)
	fmt.Fprintf(w, "vram est:  %d MB (%s weights + %s kv)\n", est.TotalMB, vram.FormatGB(est.WeightBytes), vram.FormatGB(est.KVBytes))
	fmt.Fprintf(w, "disk:      %d GB\n", diskGB)
	fmt.Fprintf(w, "max price: $%g/hr\n", maxPrice)
	if pr.Count == 0 {
		fmt.Fprintf(w, "offers:    0 matching live offers\n")
		return
	}
	fmt.Fprintf(w, "offers:    %d\n", pr.Count)
	size := catalog.DownloadBytes(m)
	fmt.Fprintf(w, "cheapest:  $%g/hr  %s  ready ~%s%s\n", pr.Cheapest, modelTransfer(pr.CheapestOffer, size), vast.FormatETA(pr.CheapestETA), dcMark(pr.CheapestOffer))
	fmt.Fprintf(w, "typical:   $%g/hr  %s  ready ~%s%s\n", pr.Typical, modelTransfer(pr.TypicalOffer, size), vast.FormatETA(pr.TypicalETA), dcMark(pr.TypicalOffer))
	fmt.Fprintf(w, "fastest:   $%g/hr  %s  ready ~%s%s\n", pr.Fastest, modelTransfer(pr.FastestOffer, size), vast.FormatETA(pr.FastestETA), dcMark(pr.FastestOffer))
	if pr.ETALow > 0 && pr.ETAHigh > pr.ETALow {
		fmt.Fprintf(w, "ready eta: %s-%s (conservative, host-specific)\n", vast.FormatETA(pr.ETALow), vast.FormatETA(pr.ETAHigh))
	}
	if pr.ChosenOffer.ID != 0 {
		fmt.Fprintf(w, "chosen:    offer %d  $%g/hr  %s%s\n", pr.ChosenOffer.ID, pr.ChosenOffer.DPHTotal, modelTransfer(pr.ChosenOffer, size), dcMark(pr.ChosenOffer))
	}
	printTransferNote(w)
}

func dcMark(o vast.Offer) string {
	if o.IsDatacenter() {
		return "  DC"
	}
	return ""
}

type UpOptions struct {
	ReplaceID       int64
	Model           catalog.Model
	Context         int
	MaxPrice        float64
	Backend         string
	Yes             bool
	Pick            picker.Select
	Usable          time.Duration
	Timeout         time.Duration
	EnvPath         string
	Hold            bool
	Filter          vast.Filter
	DiskGB          int
	MinRealDownMBps float64
	MaxDownloadETA  time.Duration
	MaxRetries      int
	Attempt         int
	Verbose         bool
	PullStall       time.Duration
	PullTimeout     time.Duration
}

func validRate(n float64) bool { return n > 0 && !math.IsInf(n, 0) && !math.IsNaN(n) }

func (rt *Runtime) Up(opt UpOptions) error {
	if !validRate(opt.MaxPrice) || opt.ReplaceID < 0 || opt.Timeout < 0 {
		return errors.New("expected a finite positive max price, valid replacement ID and positive timeout")
	}
	if opt.Timeout == 0 {
		opt.Timeout = 45 * time.Minute
	}
	if opt.MaxRetries <= 0 {
		opt.MaxRetries = 3
	}
	if opt.EnvPath == "" {
		dir, err := config.Dir()
		if err != nil {
			return err
		}
		opt.EnvPath = filepath.Join(dir, "endpoint.env")
	}
	path, err := filepath.Abs(opt.EnvPath)
	if err != nil {
		return err
	}
	opt.EnvPath = path
	if !strings.HasSuffix(strings.ToLower(path), ".env") {
		return errors.New("choose an endpoint file ending in .env")
	}
	unlock, err := acquire("session", "up")
	if err != nil {
		return err
	}
	defer unlock()
	previous, err := rt.recorded()
	if err != nil {
		return err
	}
	if previous == nil && opt.ReplaceID != 0 {
		return errors.New("replacement ID does not match a recorded lease")
	}
	pending, err := rt.readCleanup()
	if err != nil {
		return err
	}
	if err := clearStop(); err != nil {
		return err
	}
	defer func() { _ = clearStop() }()
	lease, stop := rt.beginLease()
	defer stop()
	startup, cancel := context.WithTimeout(lease.ctx, opt.Timeout)
	defer cancel()
	if err := rt.refuseExisting(startup, previous, pending, opt.ReplaceID); err != nil {
		return err
	}
	if previous == nil {
		if err := envfile.CheckAvailable(path); err != nil {
			return err
		}
	}
	m, err := hf.Prepare(startup, opt.Model, opt.Backend, opt.Context, opt.DiskGB)
	if err != nil {
		return err
	}
	opt.Model = m
	if warn := backend.WarnUnsupported(m.Backend, m.Architecture); warn != "" {
		fmt.Fprintf(rt.err(), "warning: %s\n", warn)
	}
	if previous != nil {
		if err := startup.Err(); err != nil {
			return err
		}
		// From here on this process owns the lease, so down can stop it.
		previous.Owner = lease.owner
		if err := Save(previous); err != nil {
			return err
		}
		if err := rt.destroyRecorded(previous); err != nil {
			return err
		}
		if err := envfile.CheckAvailable(path); err != nil {
			return err
		}
	}
	reader := bufio.NewReader(rt.in())
	for {
		if err := startup.Err(); err != nil {
			return err
		}
		attempt := *rt
		attempt.Vast = rt.Vast.WithContext(startup)
		err := attempt.upOnce(startup, opt, lease, reader)
		if lease.record != nil {
			// Once a request may have been accepted, only this path owns teardown.
			if cleanupErr := rt.destroyRecorded(lease.record); cleanupErr != nil {
				return errors.Join(err, cleanupErr)
			}
			lease.record = nil
		}
		var retry retryOfferError
		if !errors.As(err, &retry) {
			return err
		}
		opt = retry.opt
	}
}

func (rt *Runtime) beginLease() (*activeLease, func()) {
	ctx, cancel := signal.NotifyContext(context.Background(), notifySignals()...)
	owner, err := randomID()
	if err != nil {
		cancel()
	}
	lease := &activeLease{ctx: ctx, owner: owner}
	go func() {
		t := time.NewTicker(150 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-rt.Interrupt:
			case <-t.C:
				if !stopRequested(owner) {
					continue
				}
			}
			lease.interrupted.Store(true)
			cancel()
			return
		}
	}()
	return lease, cancel
}

// A terminal read must not hold the session lock on cancellation.
// The CLI exits on cancellation, so the reader is not reused then.
func prompt(ctx context.Context, in *bufio.Reader) error {
	answer := make(chan string, 1)
	go func() { line, _ := in.ReadString('\n'); answer <- strings.TrimSpace(line) }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case line := <-answer:
		if !strings.EqualFold(line, "yes") && !strings.EqualFold(line, "y") {
			return errors.New("cancelled")
		}
		return ctx.Err()
	}
}

func (rt *Runtime) upOnce(ctx context.Context, opt UpOptions, lease *activeLease, in *bufio.Reader) error {
	m := opt.Model
	f := opt.Filter
	f.MaxPrice = opt.MaxPrice
	f.MinRealDownMBps = opt.MinRealDownMBps
	f.DiskGB = launch.ResolveDiskGB(m, opt.DiskGB)
	list, est, err := rt.search(m, opt.Context, f)
	if err != nil {
		return err
	}
	pr := vast.SummarizePricesOpts(list.offers, list.rank)
	picking := opt.Pick != nil && !opt.Yes
	if picking {
		pr.ChosenOffer = vast.Offer{}
	}
	PrintPrice(rt.out(), m, est, pr, opt.MaxPrice, f.DiskGB)
	if pr.Count == 0 {
		return fmt.Errorf("no live offers fit this model under $%g/hr", opt.MaxPrice)
	}
	offer := pr.ChosenOffer
	if picking {
		id, err := opt.Pick(ctx, in, list.rows(opt.Usable), f.DiskGB, opt.Usable)
		if err != nil {
			return err
		}
		offer, err = list.lookup(id)
		if err != nil {
			return err
		}
		pr.ETAHigh = list.rank.ETA(offer)
	}
	if offer.ID <= 0 || !validRate(offer.DPHTotal) || offer.DPHTotal > opt.MaxPrice {
		return errors.New("missing or invalid offer quote")
	}
	fmt.Fprintf(rt.out(), "offer %d: %dx %s, %d GB disk, quoted $%g/hr%s\n  plus transfer, not limited by --max-price: %s, runtime image unknown\n", offer.ID, offer.NumGPUs, displayGPU(offer.GPUName), f.DiskGB, offer.DPHTotal, dcMark(offer), modelTransfer(offer, catalog.DownloadBytes(m)))
	if deadline, ok := ctx.Deadline(); ok && pr.ETAHigh > time.Until(deadline) {
		fmt.Fprintln(rt.err(), "warning: estimated startup may exceed the remaining timeout; startup can incur charges")
	}
	if !opt.Yes {
		_, _ = fmt.Fprint(rt.out(), "rent this GPU? [y/N] ")
		if err := prompt(ctx, in); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if picking {
		latest, _, err := rt.search(m, opt.Context, f)
		if err != nil {
			return err
		}
		if err := latest.revalidate(offer); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	keyPath, err := config.SSHKeyPath()
	if err != nil {
		return err
	}
	kp, err := sshx.LoadOrCreate(keyPath)
	if err != nil {
		return err
	}
	if err := rt.ensureSSHKey(kp.Public); err != nil {
		return err
	}
	apiKey, err := randomKey()
	if err != nil {
		return err
	}
	labelID, err := randomID()
	if err != nil {
		return err
	}
	st := &State{Account: rt.account(), Owner: lease.owner, Label: vast.LabelFor(labelID), Model: servedName(m), Repo: m.Repo, Backend: m.Backend, APIKey: apiKey, Quote: offer.DPHTotal}
	rt.Vast = rt.Vast.WithContext(ctx, apiKey)
	req := vast.CreateRequest{
		Image: backend.Image(m.Backend), Label: st.Label, Disk: f.DiskGB, Runtype: "ssh_direct",
		Onstart: launch.Onstart(m, ContextFor(m, opt.Context), apiKey, ""), Env: launch.Env(m, apiKey, ""), CancelUnavail: true,
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := Save(st); err != nil {
		return err
	}
	lease.record = st
	id, err := rt.Vast.CreateInstance(offer.ID, req)
	if err != nil {
		var ambiguous *vast.AmbiguousCreateError
		if errors.As(err, &ambiguous) && ambiguous.ReportedID > 0 {
			st.InstanceID = ambiguous.ReportedID
			if persistErr := Save(st); persistErr != nil {
				return errors.Join(err, persistErr)
			}
		}
		if vast.IsCreateRefused(err) {
			// Definitive refusal: no accepted request to reconcile.
			if clearErr := Clear(); clearErr != nil {
				return errors.Join(err, clearErr)
			}
			lease.record = nil
			if vast.IsCreateRetryable(err) {
				return rt.retryNextHost(opt, f, offer, err.Error(), 0)
			}
		}
		return err
	}
	st.InstanceID = id
	if err := Save(st); err != nil {
		return err
	}
	fmt.Fprintf(rt.out(), "instance:  %d (%s)\n", id, st.Label)
	err = rt.serve(ctx, lease.ctx, st, opt, kp, offer)
	var slow slowDownloadError
	var stalled pullStallError
	if (errors.As(err, &slow) || errors.As(err, &stalled)) && ctx.Err() == nil {
		_ = SaveHostMeasure(offer.MachineID, offer.HostID, slow.MBps)
		return rt.retryNextHost(opt, f, offer, err.Error(), slow.MBps)
	}
	// This says nothing about the download speed, so no measurement is saved.
	var unavailable sshUnavailableError
	if errors.As(err, &unavailable) && ctx.Err() == nil {
		return rt.retryNextHost(opt, f, offer, err.Error(), 0)
	}
	return err
}

func (rt *Runtime) serve(ctx, lifetime context.Context, st *State, opt UpOptions, kp *sshx.KeyPair, offer vast.Offer) error {
	m := opt.Model
	stall := NewStallWatch(opt.PullStall, opt.PullTimeout)
	inst, err := rt.waitRunning(ctx, st, stall, opt.Verbose)
	if err != nil {
		return err
	}
	if strings.TrimSpace(inst.SSHHost) == "" || inst.SSHPort <= 0 || inst.SSHPort > 65535 {
		return errors.New("instance has no valid SSH host/port")
	}
	st.SSHHost, st.SSHPort = inst.SSHHost, inst.SSHPort
	st.DPHTotal = inst.DPHTotal
	fmt.Fprintf(rt.out(), "actual:    $%g/hr\nssh:       %s:%d\n", st.DPHTotal, inst.SSHHost, inst.SSHPort)
	client, err := rt.waitSSH(ctx, inst, kp)
	if err != nil {
		return err
	}
	st.RemotePort = backend.Port(m.Backend)
	tunnel, err := sshx.StartTunnel(client, 0, st.RemotePort)
	if err != nil {
		_ = client.Close()
		return err
	}
	conn := &link{tunnel: tunnel}
	defer func() { _ = conn.tunnel.Close() }()
	_, port, err := splitHostPort(tunnel.Local)
	if err != nil {
		return err
	}
	conn.connect = func(ctx context.Context) (*sshx.Tunnel, error) {
		client, err := sshx.DialContext(ctx, st.SSHHost, st.SSHPort, "root", kp.Signer, 8*time.Second)
		if err != nil {
			return nil, err
		}
		again, err := sshx.StartTunnel(client, port, st.RemotePort)
		if err != nil {
			_ = client.Close()
			return nil, err
		}
		if again.Local != tunnel.Local {
			_ = again.Close()
			return nil, fmt.Errorf("local port %d is in use", port)
		}
		return again, nil
	}
	st.LocalPort = port
	st.BaseURL = "http://" + tunnel.Local + "/v1"
	fmt.Fprintln(rt.out(), "waiting for /v1/models ...")
	if err := rt.waitHealthy(ctx, st, opt, conn, stall, offer); err != nil {
		return err
	}
	if err := rt.retry(ctx, func() error { return conn.checkWatchdog(ctx) }); err != nil {
		return err
	}
	if err := ConfirmReadyContext(ctx, st.BaseURL, st.APIKey, st.Model); err != nil {
		return err
	}
	// A transport failure is not evidence that the model lacks tool support.
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	if err := ToolCallCheckContext(probeCtx, st.BaseURL, st.APIKey, st.Model); err != nil {
		fmt.Fprintf(rt.err(), "warning: %v\n", err)
	}
	status, err := AutoToolProbeContext(probeCtx, st.BaseURL, st.APIKey, st.Model, 3)
	cancel()
	if err != nil {
		fmt.Fprintf(rt.err(), "warning: auto tool probe: %v\n", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fmt.Fprintf(rt.out(), "tools:     %s\n", status)
	if status != catalog.ToolsUnknown {
		if err := catalog.SaveToolResult(m.Name, m.Backend, status); err != nil {
			fmt.Fprintf(rt.err(), "warning: could not save tool result: %v\n", err)
		}
	}
	if err := rt.retry(ctx, func() error {
		if _, err := rt.checkTerms(st); err != nil {
			return err
		}
		return conn.beat(ctx)
	}); err != nil {
		return err
	}
	st.EnvPath = opt.EnvPath
	if err := Save(st); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := envfile.WriteOwned(st.EnvPath, st.endpoint()); err != nil {
		return err
	}
	st.Ready = true
	if err := Save(st); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fmt.Fprintf(rt.out(), "\nendpoint ready\nOPENAI_BASE_URL=%s\nMODEL=%s\nwrote private endpoint settings to %s\n", st.BaseURL, st.Model, st.EnvPath)
	fmt.Fprintln(rt.out(), "tunnel is in the foreground; Ctrl-C destroys the instance")
	fmt.Fprintln(rt.out(), "in another terminal: vastly goose")
	if !opt.Hold {
		return nil
	}
	t := time.NewTicker(heartbeatEvery)
	defer t.Stop()
	// Stopping also cancels a check in flight and closes its connection. Report
	// the stop, not the failure it caused.
	ended := func(err error) error {
		if lifetime.Err() != nil {
			return fmt.Errorf("interrupted: %w", lifetime.Err())
		}
		return err
	}
	for {
		select {
		case <-lifetime.Done():
			return ended(nil)
		case <-conn.tunnel.Done():
		case <-t.C:
		}
		// Check identity and billing first. Those end the session at once, even
		// while SSH is down. Startup may have expired, so use the foreground lifetime.
		err := rt.retry(lifetime, func() error {
			checkCtx, cancel := context.WithTimeout(lifetime, 10*time.Second)
			defer cancel()
			active := *rt
			active.Vast = rt.Vast.WithContext(checkCtx)
			if _, err := active.checkTerms(st); err != nil {
				return fmt.Errorf("cannot verify running rental: %w", err)
			}
			return conn.beat(lifetime)
		})
		if err != nil {
			return ended(err)
		}
	}
}

func servedName(m catalog.Model) string {
	if m.Backend == backend.VLLM {
		return m.Repo
	}
	if m.Name != "" {
		return m.Name
	}
	return m.Repo
}

type slowDownloadError struct {
	MBps   float64
	Reason string
}

func (e slowDownloadError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("download too slow: %s", e.Reason)
	}
	return fmt.Sprintf("download too slow: %.1f MB/s", e.MBps)
}

type pullStallError struct {
	Reason string
}

func (e pullStallError) Error() string {
	if e.Reason == "" {
		return "image pull stalled"
	}
	return e.Reason
}

// sshUnavailableError is a host that Vast reports running but that never
// accepted an SSH connection.
type sshUnavailableError struct {
	Limit time.Duration
	Last  error
}

func (e sshUnavailableError) Error() string {
	return fmt.Sprintf("SSH not ready within %s after Vast reported the host running (%v)", e.Limit, e.Last)
}

func (rt *Runtime) retryNextHost(opt UpOptions, f vast.Filter, offer vast.Offer, reason string, mbps float64) error {
	if opt.Pick != nil && !opt.Yes {
		return fmt.Errorf("selected offer %d failed (%s); run up to choose again", offer.ID, reason)
	}
	next := opt.Attempt + 1
	if next >= opt.MaxRetries {
		return fmt.Errorf("%s after %d hosts", reason, opt.MaxRetries)
	}
	if mbps > 0 {
		fmt.Fprintf(rt.out(), "host machine %d %s; measured %.1f MB/s; retry %d/%d with the next offer\n", offer.MachineID, reason, mbps, next+1, opt.MaxRetries)
	} else {
		fmt.Fprintf(rt.out(), "offer %d skipped: %s; retry %d/%d with the next offer\n", offer.ID, reason, next+1, opt.MaxRetries)
	}
	retry := opt
	// Interactive consent applies only to the quoted offer.
	retry.Attempt = next
	retry.Filter = f
	if retry.Filter.ExcludeMachines == nil {
		retry.Filter.ExcludeMachines = map[int64]bool{}
	}
	if retry.Filter.ExcludeHosts == nil {
		retry.Filter.ExcludeHosts = map[int64]bool{}
	}
	if retry.Filter.ExcludeOffers == nil {
		retry.Filter.ExcludeOffers = map[int64]bool{}
	}
	if offer.ID != 0 {
		retry.Filter.ExcludeOffers[offer.ID] = true
	}
	if offer.MachineID != 0 {
		retry.Filter.ExcludeMachines[offer.MachineID] = true
	}
	if offer.HostID != 0 {
		retry.Filter.ExcludeHosts[offer.HostID] = true
	}
	return retryOfferError{opt: retry}
}

func (rt *Runtime) showPull(prog *progressPrinter, inst *vast.Instance, verbose bool) {
	if inst == nil {
		return
	}
	prog.line(pullPhase(inst.ActualStatus, redactSecrets(inst.StatusMsg)), false)
	if verbose {
		raw := strings.TrimSpace(ansiRE.ReplaceAllString(inst.StatusMsg, ""))
		if raw != "" {
			prog.done()
			fmt.Fprintln(rt.out(), redactSecrets(raw))
		}
	}
}

func (rt *Runtime) dumpPullFailure(id int64, inst *vast.Instance) {
	if inst != nil {
		raw := strings.TrimSpace(inst.StatusMsg)
		if raw != "" {
			fmt.Fprintf(rt.err(), "last status: %s\n", redactSecrets(raw))
		}
	}
	logs, err := rt.Vast.FetchLogs(id)
	if err != nil || strings.TrimSpace(logs) == "" {
		return
	}
	fmt.Fprintf(rt.err(), "container logs:\n%s\n", redactSecrets(strings.TrimSpace(logs)))
}

func redactSecrets(s string) string {
	secrets := []string{config.HFToken()}
	if key, err := config.VastAPIKey(); err == nil {
		secrets = append(secrets, key)
	}
	if st, err := Load(); err == nil && st != nil {
		secrets = append(secrets, st.APIKey)
	}
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}

func wait(ctx context.Context, delay time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}

func (rt *Runtime) checkTerms(st *State) (*vast.Instance, error) {
	i, err := rt.Vast.GetInstance(st.InstanceID)
	if err != nil {
		return nil, err
	}
	if i.Label != st.Label {
		return nil, fmt.Errorf("%w: label mismatch for %d", vast.ErrIdentity, st.InstanceID)
	}
	if !st.Seen {
		st.Seen = true
		if err := Save(st); err != nil {
			return nil, err
		}
	}
	if !validRate(i.DPHTotal) || i.DPHTotal > st.Quote {
		return nil, fmt.Errorf("instance %d returned missing or above-quote rate $%g/hr (agreed $%g/hr)", i.ID, i.DPHTotal, st.Quote)
	}
	if st.SSHHost != "" && (st.SSHHost != i.SSHHost || st.SSHPort != i.SSHPort) {
		return nil, errors.New("instance SSH endpoint changed")
	}

	switch strings.ToLower(i.ActualStatus) {
	case "exited", "unknown", "offline", "destroyed", "stopped":
		return nil, fmt.Errorf("instance %d entered status %s", i.ID, i.ActualStatus)
	}
	return i, nil
}

func (rt *Runtime) checkInstance(st *State) (*vast.Instance, error) {
	i, err := rt.checkTerms(st)
	if err != nil {
		return nil, err
	}
	if fatal := rt.fatalFromInstance(i); fatal != "" {
		return nil, fatalInstanceError(fatal)
	}
	return i, nil
}

func (rt *Runtime) waitRunning(ctx context.Context, st *State, stall *StallWatch, verbose bool) (*vast.Instance, error) {
	prog := newProgressPrinter(rt.out())
	defer prog.done()
	failing := outage{out: rt.err()}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		inst, err := rt.checkInstance(st)
		if err != nil {
			// A new contract may not be visible yet.
			if !errors.Is(err, vast.ErrNoInstance) {
				if err := failing.pause(ctx, err); err != nil {
					return nil, err
				}
				continue
			}
			failing.over()
		} else {
			failing.over()
			if strings.EqualFold(inst.ActualStatus, "running") {
				prog.line("image: running", true)
				return inst, nil
			}
			rt.showPull(prog, inst, verbose)
			if stalled, reason := stall.Observe(time.Now(), inst.ActualStatus, inst.StatusMsg); stalled {
				rt.dumpPullFailure(st.InstanceID, inst)
				return nil, pullStallError{Reason: reason}
			}
		}
		if err := wait(ctx, 2*time.Second); err != nil {
			return nil, err
		}
	}
}

// waitSSH gives one host sshReadyTimeout, within the overall startup deadline.
// Only sshUnavailableError allows another host.
func (rt *Runtime) waitSSH(ctx context.Context, inst *vast.Instance, kp *sshx.KeyPair) (*ssh.Client, error) {
	started := time.Now()
	deadline := started.Add(sshReadyTimeout)
	overall, bounded := ctx.Deadline()
	bounded = bounded && !overall.After(deadline)
	if bounded {
		deadline = overall
	}
	fmt.Fprintf(rt.out(), "waiting for SSH, up to %s ...\n", time.Until(deadline).Round(time.Second))
	prog := newProgressPrinter(rt.out())
	defer prog.done()
	last := errors.New("no answer")
	client, err := sshx.WaitSSHContext(ctx, inst.SSHHost, inst.SSHPort, "root", kp.Signer, deadline, func(err error) {
		last = err
		line := fmt.Sprintf("ssh: not ready after %s: %v", time.Since(started).Truncate(10*time.Second), err)
		prog.line(line[:min(len(line), 100)], false)
	})
	switch {
	case err == nil:
		prog.line("ssh: connected", true)
		return client, nil
	case errors.Is(ctx.Err(), context.Canceled) || sshx.Definitive(err):
		return nil, err
	case errors.Is(err, sshx.ErrAuth):
		return nil, fmt.Errorf("the host answered but did not accept this computer's SSH key, so no other host is tried; check the SSH keys in your Vast account: %w", err)
	case bounded || ctx.Err() != nil:
		return nil, fmt.Errorf("startup timeout reached while waiting for SSH (%v)", last)
	}
	rt.showLastLog(ctx, inst.ID)
	return nil, sshUnavailableError{Limit: sshReadyTimeout, Last: err}
}

// showLastLog prints the last container log line, which often names the cause.
func (rt *Runtime) showLastLog(ctx context.Context, id int64) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	logs, err := rt.Vast.WithContext(ctx).FetchLogs(id)
	logs = strings.TrimSpace(ansiRE.ReplaceAllString(logs, ""))
	if err != nil || logs == "" {
		return
	}
	line := logs[strings.LastIndexAny(logs, "\r\n")+1:]
	fmt.Fprintf(rt.err(), "last container log: %s\n", redactSecrets(line))
}

func (rt *Runtime) waitHealthy(ctx context.Context, st *State, opt UpOptions, conn *link, stall *StallWatch, offer vast.Offer) error {
	prog := newProgressPrinter(rt.out())
	defer prog.done()
	total := catalog.DownloadBytes(opt.Model)
	tracker := NewSpeedTrackerFor(total)
	minMBps, maxETA := opt.MinRealDownMBps, opt.MaxDownloadETA
	if minMBps <= 0 {
		minMBps = 30
	}
	if maxETA <= 0 {
		maxETA = 25 * time.Minute
	}
	failing := outage{out: rt.err()}
	duFailed := false
	loading := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		inst, err := rt.checkInstance(st)
		if err == nil {
			err = conn.beat(ctx)
		}
		if err != nil {
			if err := failing.pause(ctx, err); err != nil {
				return err
			}
			continue
		}
		failing.over()
		if !strings.EqualFold(inst.ActualStatus, "running") {
			rt.showPull(prog, inst, opt.Verbose)
			if stalled, reason := stall.Observe(time.Now(), inst.ActualStatus, inst.StatusMsg); stalled {
				return pullStallError{Reason: reason}
			}
		}
		probeErr := WaitModelsOnceContext(ctx, st.BaseURL, st.APIKey, st.Model)
		if probeErr == nil && strings.EqualFold(inst.ActualStatus, "running") {
			if mbps, ok := tracker.WindowMBps(); ok && mbps > 0 {
				_ = SaveHostMeasure(offer.MachineID, offer.HostID, mbps)
			}
			return ctx.Err()
		}
		if !duFailed && total > 0 {
			n, err := measureDownload(ctx, conn.tunnel.Client())
			if err != nil {
				duFailed = true
				prog.line("download progress unavailable; waiting for /v1/models", true)
			} else {
				now := time.Now()
				shown := tracker.Observe(now, n)
				if trip, mbps, reason := tracker.Decision(now, minMBps, maxETA); trip {
					fmt.Fprintf(rt.out(), "download speed %.1f MB/s: %s\n", mbps, reason)
					return slowDownloadError{MBps: mbps, Reason: reason}
				}
				if shown+50_000_000 >= total { // within 50 MB of the catalog size
					loading = true
					prog.line("loading into GPU", false)
				} else {
					speed := 0.0
					var eta time.Duration
					if mbps, ok := tracker.WindowMBps(); ok {
						speed = mbps * 1_000_000
						if speed > 0 && total > shown {
							remain := float64(total-shown) / speed
							eta = time.Duration(remain * float64(time.Second))
						}
					}
					prog.line(FormatProgress("download", shown, total, speed, eta), false)
				}
			}
		} else if loading || duFailed {
			prog.line("loading into GPU", false)
		}
		if err := wait(ctx, 3*time.Second); err != nil {
			return fmt.Errorf("waiting for model discovery (%v): %w", probeErr, err)
		}
	}
}
func fatalInstanceError(fatal string) error {
	if vast.IsNoSpace(fatal) {
		return fmt.Errorf("instance failed: %s; retry with a larger --disk", fatal)
	}
	return fmt.Errorf("instance failed: %s", fatal)
}

func (rt *Runtime) fatalFromInstance(inst *vast.Instance) string {
	if inst == nil {
		return ""
	}
	if hit := vast.FatalLog(inst.StatusMsg); hit != "" {
		return hit + ": " + redactSecrets(strings.TrimSpace(inst.StatusMsg))
	}
	logs, err := rt.Vast.FetchLogs(inst.ID)
	if err != nil || logs == "" {
		return ""
	}
	if hit := vast.FatalLog(logs); hit != "" {
		if vast.IsNoSpace(logs) {
			return "no space left on device"
		}
		return hit
	}
	return ""
}

func (rt *Runtime) ensureSSHKey(pub string) error {
	keys, err := rt.Vast.ListSSHKeys()
	if err != nil {
		return err
	}
	want := strings.TrimSpace(pub)
	for _, k := range keys {
		if strings.Contains(k, strings.Fields(want)[1]) {
			return nil
		}
	}
	return rt.Vast.CreateSSHKey(pub)
}

func (rt *Runtime) Status() error {
	list, err := rt.Vast.ListInstances()
	if err != nil {
		return err
	}
	st, err := rt.recorded()
	if err != nil {
		return err
	}
	if st != nil {
		fmt.Fprintf(rt.out(), "recorded lease %s (id %d)\n", st.Label, st.InstanceID)
	}
	journal, err := rt.readCleanup()
	if err != nil {
		return err
	}
	if len(journal.Pending) > 0 {
		fmt.Fprintf(rt.out(), "warning: unresolved cleanup %v; check the Vast console\n", journal.Pending)
	}

	holder, active, err := activeUp()
	if err != nil {
		return err
	}
	if active {
		fmt.Fprintf(rt.out(), "active session: %s\n", holder)
	}
	n := 0
	now := time.Now()
	for _, inst := range list {
		if !vast.IsVastlyLabel(inst.Label) {
			continue
		}
		n++
		cost := 0.0
		if inst.StartDate > 0 && inst.DPHTotal > 0 {
			hours := now.Sub(time.Unix(int64(inst.StartDate), 0)).Hours()
			if hours > 0 {
				cost = hours * inst.DPHTotal
			}
		}
		price := inst.DPHTotal
		fmt.Fprintf(rt.out(), "instance %d  %s  %s  actual $%g/hr  spent~$%.3f  %s\n",
			inst.ID, inst.Label, inst.ActualStatus, price, cost, inst.GPUName)
		if st != nil && st.InstanceID == inst.ID && st.Label == inst.Label {
			if st.Quote > 0 {
				fmt.Fprintf(rt.out(), "  initial quote $%g/hr\n", st.Quote)
			}
			if st.Ready && !st.Deleting && active {
				fmt.Fprintf(rt.out(), "  endpoint %s  model %s\n", st.BaseURL, st.Model)
			}
		}
	}
	if n == 0 {
		if st != nil {
			return fmt.Errorf("recorded lease is not visible; verify in the Vast console before retrying")
		}
		fmt.Fprintf(rt.out(), "no vastly instances\n")
		return nil
	}
	if !active {
		fmt.Fprintf(rt.out(), "warning: no running local up process; a vastly instance may be orphaned. Run vastly down.\n")
	}
	return nil
}

func randomKey() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "vk-" + hex.EncodeToString(b[:]), nil
}

func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func splitHostPort(addr string) (string, int, error) {
	host, port, err := splitHP(addr)
	return host, port, err
}

func splitHP(addr string) (string, int, error) {
	h, p, err := netSplit(addr)
	return h, p, err
}
