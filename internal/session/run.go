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
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/niljub/vastly/internal/backend"
	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/config"
	"github.com/niljub/vastly/internal/envfile"
	"github.com/niljub/vastly/internal/hf"
	"github.com/niljub/vastly/internal/launch"
	"github.com/niljub/vastly/internal/sshx"
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vram"
)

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

func (rt *Runtime) Price(m catalog.Model, context int, f vast.Filter) (vast.PriceRange, vram.Estimate, error) {
	if err := RequireWeightSize(m); err != nil {
		return vast.PriceRange{}, vram.Estimate{}, err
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
		return vast.PriceRange{}, est, fmt.Errorf("max price must be finite and positive")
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
		return vast.PriceRange{}, est, err
	}
	offers = vast.FilterOffers(offers, f)
	return vast.SummarizePricesOpts(offers, vast.RankOpts{
		ModelBytes:   catalog.DownloadBytes(m),
		MeasuredMBps: measured,
	}), est, nil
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
	fmt.Fprintf(w, "cheapest:  $%g/hr  ready ~%s%s\n", pr.Cheapest, vast.FormatETA(pr.CheapestETA), dcMark(pr.CheapestOffer))
	fmt.Fprintf(w, "typical:   $%g/hr  ready ~%s%s\n", pr.Typical, vast.FormatETA(pr.TypicalETA), dcMark(pr.TypicalOffer))
	fmt.Fprintf(w, "fastest:   $%g/hr  ready ~%s%s\n", pr.Fastest, vast.FormatETA(pr.FastestETA), dcMark(pr.FastestOffer))
	if pr.ETALow > 0 && pr.ETAHigh > pr.ETALow {
		fmt.Fprintf(w, "ready eta: %s-%s (conservative, host-specific)\n", vast.FormatETA(pr.ETALow), vast.FormatETA(pr.ETAHigh))
	}
	if pr.ChosenOffer.ID != 0 {
		fmt.Fprintf(w, "chosen:    offer %d  $%g/hr%s\n", pr.ChosenOffer.ID, pr.ChosenOffer.DPHTotal, dcMark(pr.ChosenOffer))
	}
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
		opt.Timeout = 30 * time.Minute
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
	unlock, err := acquire("session")
	if err != nil {
		return err
	}
	defer unlock()
	previous, err := rt.recorded()
	if err != nil {
		return err
	}
	if previous != nil && (opt.ReplaceID == 0 || opt.ReplaceID != previous.InstanceID) {
		return fmt.Errorf("recorded lease %s (id %d) is unresolved; run vastly status and vastly down before renting again", previous.Label, previous.InstanceID)
	}
	if previous == nil && opt.ReplaceID != 0 {
		return errors.New("replacement ID does not match a recorded lease")
	}
	pending, err := rt.readCleanup()
	if err != nil {
		return err
	}
	if len(pending.Pending) > 0 {
		return fmt.Errorf("unresolved cleanup for %v; run vastly down <id> first", pending.Pending)
	}
	if previous == nil {
		if err := envfile.CheckAvailable(path); err != nil {
			return err
		}
	}
	if err := WritePID(); err != nil {
		return err
	}
	defer func() { _ = ClearPID() }()
	lease, stop := rt.beginLease()
	defer stop()
	startup, cancel := context.WithTimeout(lease.ctx, opt.Timeout)
	defer cancel()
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
	pr, est, err := rt.Price(m, opt.Context, f)
	if err != nil {
		return err
	}
	PrintPrice(rt.out(), m, est, pr, opt.MaxPrice, f.DiskGB)
	if pr.Count == 0 {
		return fmt.Errorf("no live offers fit this model under $%g/hr", opt.MaxPrice)
	}
	offer := pr.ChosenOffer
	if offer.ID <= 0 || !validRate(offer.DPHTotal) || offer.DPHTotal > opt.MaxPrice {
		return errors.New("missing or invalid offer quote")
	}
	fmt.Fprintf(rt.out(), "offer %d: %dx %s, %d GB disk, quoted $%g/hr%s (transfer may be billed separately)\n", offer.ID, offer.NumGPUs, offer.GPUName, f.DiskGB, offer.DPHTotal, dcMark(offer))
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
			st.InstanceID, st.Ambiguous = ambiguous.ReportedID, true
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
	st.InstanceID, st.unseen = id, true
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
	deadline, _ := ctx.Deadline()
	client, err := sshx.WaitSSHContext(ctx, inst.SSHHost, inst.SSHPort, "root", kp.Signer, deadline)
	if err != nil {
		return err
	}
	st.RemotePort = backend.Port(m.Backend)
	tunnel, err := sshx.StartTunnel(client, 0, st.RemotePort)
	if err != nil {
		_ = client.Close()
		return err
	}
	defer func() { _ = tunnel.Close() }()
	_, port, err := splitHostPort(tunnel.Local)
	if err != nil {
		return err
	}
	st.LocalPort = port
	st.BaseURL = "http://" + tunnel.Local + "/v1"
	fmt.Fprintln(rt.out(), "waiting for /v1/models ...")
	if err := rt.waitHealthy(ctx, st, opt, tunnel, stall, offer); err != nil {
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
	select {
	case <-tunnel.Done():
		return errors.New("SSH tunnel lost before readiness")
	default:
	}
	if _, err := rt.checkTerms(st); err != nil {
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
	select {
	case <-tunnel.Done():
		return errors.New("SSH tunnel lost while saving endpoint")
	default:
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
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-lifetime.Done():
			return fmt.Errorf("interrupted: %w", lifetime.Err())
		case <-tunnel.Done():
			return errors.New("SSH tunnel lost; stopping rental")
		case <-t.C:
			if err := checkRunningWithRetry(lifetime, func() error {
				_, err := sshx.RunContext(lifetime, client, "touch /tmp/vastly-heartbeat", 5*time.Second)
				return err
			}, func(error) bool {
				select {
				case <-tunnel.Done():
					return false
				default:
					return true
				}
			}); err != nil {
				return fmt.Errorf("heartbeat failed: %w", err)
			}
			// Startup may have expired. Use the foreground lifetime to recheck
			// identity and billing, without letting a hung request starve the watchdog.
			checkCtx, cancel := context.WithTimeout(lifetime, 10*time.Second)
			active := *rt
			active.Vast = rt.Vast.WithContext(checkCtx)
			err := checkRunningWithRetry(checkCtx, func() error { _, err := active.checkTerms(st); return err }, transientTerms)
			cancel()
			if err != nil {
				return fmt.Errorf("cannot verify running rental: %w", err)
			}
		}
	}
}

// Retry once while the lease is live. Ownership and price errors are definitive.
func checkRunningWithRetry(ctx context.Context, check func() error, retry func(error) bool) error {
	err := check()
	if err == nil || !retry(err) {
		return err
	}
	if err := wait(ctx, 250*time.Millisecond); err != nil {
		return err
	}
	return check()
}
func transientTerms(err error) bool {
	var api *vast.HTTPError
	var network net.Error
	return (errors.As(err, &api) && api.Status >= 500) || errors.As(err, &network)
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

func (rt *Runtime) retryNextHost(opt UpOptions, f vast.Filter, offer vast.Offer, reason string, mbps float64) error {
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
		return nil, fmt.Errorf("%w: label mismatch for %d", vast.ErrInventory, st.InstanceID)
	}
	st.unseen = false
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
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		inst, err := rt.checkInstance(st)
		if err != nil {
			var apiErr *vast.HTTPError
			if !errors.As(err, &apiErr) || (apiErr.Status != 404 && apiErr.Status < 500) {
				return nil, err
			}
		} else {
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

func (rt *Runtime) waitHealthy(ctx context.Context, st *State, opt UpOptions, tunnel *sshx.Tunnel, stall *StallWatch, offer vast.Offer) error {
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
	client := tunnel.Client()
	duFailed := false
	loading := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tunnel.Done():
			return errors.New("SSH tunnel lost during startup")
		default:
		}
		inst, err := rt.checkInstance(st)
		if err != nil {
			return err
		}
		if !strings.EqualFold(inst.ActualStatus, "running") {
			rt.showPull(prog, inst, opt.Verbose)
			if stalled, reason := stall.Observe(time.Now(), inst.ActualStatus, inst.StatusMsg); stalled {
				return pullStallError{Reason: reason}
			}
		}
		if _, err := sshx.RunContext(ctx, client, "touch /tmp/vastly-heartbeat", 5*time.Second); err != nil {
			return fmt.Errorf("startup heartbeat failed: %w", err)
		}
		probeErr := WaitModelsOnceContext(ctx, st.BaseURL, st.APIKey, st.Model)
		if probeErr == nil && strings.EqualFold(inst.ActualStatus, "running") {
			if mbps, ok := tracker.WindowMBps(); ok && mbps > 0 {
				_ = SaveHostMeasure(offer.MachineID, offer.HostID, mbps)
			}
			return ctx.Err()
		}
		if !duFailed && total > 0 {
			n, err := measureDownload(ctx, client)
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

	n := 0
	now := time.Now()
	active := upProcessAlive() && sessionLocked()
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

// A PID can be recycled after a crash. Only the lock proves a live owner.
func sessionLocked() bool {
	unlock, err := acquire("session")
	if err == nil {
		unlock()
	}
	return errors.Is(err, errBusy)
}

func upProcessAlive() bool {
	path, err := pidPath()
	if err != nil {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return false
	}
	pid, _ := strconv.Atoi(fields[0])
	if len(fields) == 2 {
		if current := processIdentity(pid); current != "" && current != fields[1] {
			return false
		}
	}
	if pid <= 0 {
		return false
	}
	return processAlive(pid)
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
