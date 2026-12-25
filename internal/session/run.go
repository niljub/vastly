package session

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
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
	"golang.org/x/crypto/ssh"
)

type Runtime struct {
	Vast      *vast.Client
	Stdout    io.Writer
	Stderr    io.Writer
	Stdin     io.Reader
	Interrupt <-chan struct{} // optional test hook; nil uses OS signals only
}

type activeLease struct {
	mu          sync.Mutex
	label       string
	id          int64
	model       string
	backend     string
	apiKey      string
	interrupted atomic.Bool
	cancel      context.CancelFunc
	ctx         context.Context
	envPath     string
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
	if f.MaxPrice <= 0 {
		f.MaxPrice = config.DefaultMaxPrice
	}
	slowM, slowH, measured := SlowHostIDs(30)
	if f.ExcludeMachines == nil {
		f.ExcludeMachines = slowM
	}
	if f.ExcludeHosts == nil {
		f.ExcludeHosts = slowH
	}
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
	fmt.Fprintf(w, "max price: $%.2f/hr\n", maxPrice)
	if pr.Count == 0 {
		fmt.Fprintf(w, "offers:    0 matching live offers\n")
		return
	}
	fmt.Fprintf(w, "offers:    %d\n", pr.Count)
	fmt.Fprintf(w, "cheapest:  $%.3f/hr  ready ~%s%s\n", pr.Cheapest, vast.FormatETA(pr.CheapestETA), dcMark(pr.CheapestOffer))
	fmt.Fprintf(w, "typical:   $%.3f/hr  ready ~%s%s\n", pr.Typical, vast.FormatETA(pr.TypicalETA), dcMark(typicalOffer(pr)))
	fmt.Fprintf(w, "fastest:   $%.3f/hr  ready ~%s%s\n", pr.Fastest, vast.FormatETA(pr.FastestETA), dcMark(fastestOffer(pr)))
	if pr.ETALow > 0 && pr.ETAHigh > pr.ETALow {
		fmt.Fprintf(w, "ready eta: %s-%s (conservative, host-specific)\n", vast.FormatETA(pr.ETALow), vast.FormatETA(pr.ETAHigh))
	}
	if pr.ChosenOffer.ID != 0 {
		fmt.Fprintf(w, "chosen:    offer %d  $%.3f/hr%s\n", pr.ChosenOffer.ID, pr.ChosenOffer.DPHTotal, dcMark(pr.ChosenOffer))
	}
}

func dcMark(o vast.Offer) string {
	if o.IsDatacenter() {
		return "  DC"
	}
	return ""
}

func typicalOffer(pr vast.PriceRange) vast.Offer {
	if pr.ChosenOffer.DPHTotal == pr.Typical {
		return pr.ChosenOffer
	}
	return pr.CheapestOffer
}

func fastestOffer(pr vast.PriceRange) vast.Offer {
	return pr.ChosenOffer
}

type UpOptions struct {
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

func (rt *Runtime) Up(opt UpOptions) error {
	if err := rt.reconcileRecorded(); err != nil {
		return err
	}
	lease, stop := rt.beginLease()
	defer stop()
	for {
		err := rt.upOnce(opt, lease)
		var retry retryOfferError
		if errors.As(err, &retry) {
			if lease.interrupted.Load() {
				return rt.finishInterrupt(lease)
			}
			opt = retry.opt
			continue
		}
		if lease.interrupted.Load() && err == nil {
			return rt.finishInterrupt(lease)
		}
		return err
	}
}

func (rt *Runtime) beginLease() (*activeLease, func()) {
	ctx, cancel := signal.NotifyContext(context.Background(), notifySignals()...)
	lease := &activeLease{cancel: cancel, ctx: ctx}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			lease.interrupted.Store(true)
		case <-rt.Interrupt:
			lease.interrupted.Store(true)
			cancel()
		case <-done:
		}
	}()
	go func() {
		t := time.NewTicker(200 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				if stopRequested() {
					lease.interrupted.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	return lease, func() {
		close(done)
		cancel()
	}
}

func (rt *Runtime) upOnce(opt UpOptions, lease *activeLease) error {
	m := opt.Model
	if opt.Backend != "" {
		b, err := backend.Normalize(opt.Backend)
		if err != nil {
			return err
		}
		if b != "" {
			m.Backend = b
		}
	}
	if warn := backend.WarnUnsupported(m.Backend, m.Architecture); warn != "" {
		fmt.Fprintf(rt.err(), "warning: %s\n", warn)
	}
	if err := hf.RequireAccess(m.Repo, config.HFToken()); err != nil {
		return err
	}
	if err := hf.RequireCompleteShards(m.Files); err != nil {
		return err
	}
	if len(m.Files) > 0 {
		if err := hf.VerifyArtifacts(m.Repo, m.Files, config.HFToken()); err != nil {
			return err
		}
	}
	if opt.MaxPrice <= 0 {
		opt.MaxPrice = config.DefaultMaxPrice
	}
	if opt.Timeout <= 0 {
		opt.Timeout = 30 * time.Minute
	}
	if opt.EnvPath == "" {
		opt.EnvPath = ".env"
	}
	if opt.MaxRetries <= 0 {
		opt.MaxRetries = 3
	}
	_ = WritePID()
	defer func() { _ = ClearPID() }()

	f := opt.Filter
	if f.MaxPrice <= 0 {
		f.MaxPrice = opt.MaxPrice
	}
	diskGB := launch.ResolveDiskGB(m, opt.DiskGB)
	f.DiskGB = diskGB
	pr, est, err := rt.Price(m, opt.Context, f)
	if err != nil {
		return err
	}
	PrintPrice(rt.out(), m, est, pr, opt.MaxPrice, diskGB)
	if pr.Count == 0 {
		return fmt.Errorf("no live offers fit this model under $%.2f/hr", opt.MaxPrice)
	}
	offer := pr.ChosenOffer
	if offer.ID == 0 {
		offer = pr.CheapestOffer
	}
	fmt.Fprintf(rt.out(), "renting:   offer %d  %dx %s  $%.3f/hr incl. storage%s\n", offer.ID, max(offer.NumGPUs, 1), offer.GPUName, offer.DPHTotal, dcMark(offer))
	fmt.Fprintf(rt.out(), "host:      advertised inet_down=%.0f (unreliable)  gpu_mem_bw=%.0f GB/s  compute_cap=%.1f\n", offer.InetDown, offer.GPUMemBW, float64(offer.ComputeCap)/100)
	if !opt.Yes {
		fmt.Fprintf(rt.out(), "rent this GPU? [y/N] ")
		line, _ := bufio.NewReader(rt.in()).ReadString('\n')
		if strings.ToLower(strings.TrimSpace(line)) != "y" && strings.ToLower(strings.TrimSpace(line)) != "yes" {
			return fmt.Errorf("cancelled")
		}
	}

	if _, err := config.EnsureDir(); err != nil {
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
	label := vast.LabelFor(labelID)
	lease.mu.Lock()
	lease.label = label
	lease.model = servedName(m)
	lease.backend = m.Backend
	lease.apiKey = apiKey
	lease.id = 0
	lease.mu.Unlock()
	lease.envPath = opt.EnvPath
	if err := Save(&State{Label: label, Model: servedName(m), Repo: m.Repo, Backend: m.Backend, APIKey: apiKey}); err != nil {
		return err
	}
	if lease.interrupted.Load() {
		return rt.finishInterrupt(lease)
	}
	ctx := ContextFor(m, opt.Context)
	req := vast.CreateRequest{
		Image:         backend.Image(m.Backend),
		Label:         label,
		Disk:          diskGB,
		Runtype:       "ssh_direct",
		Onstart:       launch.Onstart(m, ctx, apiKey, config.HFToken()),
		Env:           launch.Env(m, apiKey, config.HFToken()),
		CancelUnavail: true,
	}

	id, err := rt.Vast.CreateInstance(offer.ID, req)
	if lease.interrupted.Load() {
		if id != 0 {
			lease.setID(id)
			_ = Save(&State{InstanceID: id, Label: label, Model: servedName(m), Repo: m.Repo, Backend: m.Backend, APIKey: apiKey})
		}
		return rt.finishInterrupt(lease)
	}
	if err != nil {
		return rt.handleCreateFailure(opt, f, offer, lease, err)
	}
	lease.setID(id)
	if err := Save(&State{InstanceID: id, Label: label, Model: servedName(m), Repo: m.Repo, Backend: m.Backend, APIKey: apiKey, DPHTotal: offer.DPHTotal}); err != nil {
		_ = rt.destroyLease(lease, "state write failed")
		return err
	}
	fmt.Fprintf(rt.out(), "instance:  %d (%s)\n", id, label)

	destroy := func(reason string) error {
		return rt.destroyLease(lease, reason)
	}

	deadline := time.Now().Add(opt.Timeout)
	stall := NewStallWatch(opt.PullStall, opt.PullTimeout)
	if lease.interrupted.Load() {
		return rt.finishInterrupt(lease)
	}
	inst, err := rt.waitRunning(id, deadline, stall, opt.Verbose)
	if lease.interrupted.Load() {
		return rt.finishInterrupt(lease)
	}
	if err != nil {
		var stalled pullStallError
		if errors.As(err, &stalled) {
			_ = SaveHostMeasure(offer.MachineID, offer.HostID, 0)
			if derr := destroy("image pull stalled"); derr != nil {
				return derr
			}
			return rt.retryNextHost(opt, f, offer, stalled.Error(), 0)
		}
		if derr := destroy("failed to start"); derr != nil {
			return derr
		}
		return err
	}
	if fatal := rt.fatalFromInstance(inst); fatal != "" {
		if derr := destroy("fatal container error"); derr != nil {
			return derr
		}
		return fatalInstanceError(fatal)
	}

	remotePort := backend.Port(m.Backend)
	var baseURL string
	var tunnel *sshx.Tunnel
	localPort := 0

	if inst.SSHHost == "" || inst.SSHPort == 0 {
		if derr := destroy("missing ssh endpoint"); derr != nil {
			return derr
		}
		return fmt.Errorf("instance has no ssh host/port")
	}
	fmt.Fprintf(rt.out(), "ssh:       %s:%d\n", inst.SSHHost, inst.SSHPort)
	client, err := sshx.WaitSSHContext(lease.ctx, inst.SSHHost, inst.SSHPort, "root", kp.Signer, deadline)
	if err != nil {
		if lease.interrupted.Load() {
			return rt.finishInterrupt(lease)
		}
		if derr := destroy("ssh failed"); derr != nil {
			return derr
		}
		return err
	}
	lp, err := sshx.FreePort()
	if err != nil {
		_ = client.Close()
		if derr := destroy("local port"); derr != nil {
			return derr
		}
		return err
	}
	tunnel, err = sshx.StartTunnel(client, lp, remotePort)
	if err != nil {
		_ = client.Close()
		if derr := destroy("tunnel failed"); derr != nil {
			return derr
		}
		return err
	}
	defer func() { _ = tunnel.Close() }()
	localPort = lp
	if host, p, err := splitHostPort(tunnel.Local); err == nil {
		localPort = p
		baseURL = fmt.Sprintf("http://%s:%d/v1", host, p)
	} else {
		baseURL = fmt.Sprintf("http://127.0.0.1:%d/v1", lp)
	}

	fmt.Fprintf(rt.out(), "waiting for /v1/models ...\n")
	var sshForProgress *ssh.Client
	if tunnel != nil {
		sshForProgress = tunnel.Client()
	}
	minMBps := opt.MinRealDownMBps
	if minMBps <= 0 {
		minMBps = 30
	}
	maxETA := opt.MaxDownloadETA
	if maxETA <= 0 {
		maxETA = 25 * time.Minute
	}
	if err := rt.waitHealthy(id, baseURL, apiKey, deadline, m, sshForProgress, minMBps, maxETA, stall, opt.Verbose); err != nil {
		var slow slowDownloadError
		if errors.As(err, &slow) {
			_ = SaveHostMeasure(offer.MachineID, offer.HostID, slow.MBps)
			if derr := destroy("slow download"); derr != nil {
				return derr
			}
			return rt.retryNextHost(opt, f, offer, slow.Error(), slow.MBps)
		}
		var stalled pullStallError
		if errors.As(err, &stalled) {
			_ = SaveHostMeasure(offer.MachineID, offer.HostID, 0)
			if derr := destroy("image pull stalled"); derr != nil {
				return derr
			}
			return rt.retryNextHost(opt, f, offer, stalled.Error(), 0)
		}
		if derr := destroy("health check failed"); derr != nil {
			return derr
		}
		return err
	}
	if sshForProgress != nil {
		if n, err := measureDownload(sshForProgress); err == nil && n > 0 {
			// Record a successful host using the catalog size over a nominal window if we have no better sample.
			_ = n
		}
	}
	fmt.Fprintf(rt.out(), "health:    ok\n")
	if err := ConfirmReady(baseURL, apiKey, servedName(m)); err != nil {
		if lease.interrupted.Load() {
			return rt.finishInterrupt(lease)
		}
		if derr := destroy("completion not ready"); derr != nil {
			return derr
		}
		return err
	}
	if err := ToolCallCheck(baseURL, apiKey, servedName(m)); err != nil {
		fmt.Fprintf(rt.err(), "warning: %v\n", err)
	}
	status, probeErr := AutoToolProbe(baseURL, apiKey, servedName(m), 3)
	if probeErr != nil && status != "ok" {
		fmt.Fprintf(rt.err(), "warning: auto tool probe: %v\n", probeErr)
	}
	if status == "ok" {
		fmt.Fprintf(rt.out(), "tools:     ok\n")
	} else {
		fmt.Fprintf(rt.out(), "tools:     unreliable (auto mode returns text)\n")
		status = "unreliable"
	}
	if err := catalog.SaveToolResult(m.Name, m.Backend, status); err != nil {
		fmt.Fprintf(rt.err(), "warning: could not save tool result: %v\n", err)
	}

	st := &State{
		InstanceID: id,
		Label:      label,
		Model:      servedName(m),
		Repo:       m.Repo,
		Backend:    m.Backend,
		APIKey:     apiKey,
		LocalPort:  localPort,
		RemotePort: remotePort,
		BaseURL:    baseURL,
		DPHTotal:   offer.DPHTotal,
		SSHHost:    inst.SSHHost,
		SSHPort:    inst.SSHPort,
	}
	if st.DPHTotal == 0 {
		st.DPHTotal = inst.DPHTotal
	}
	if err := Save(st); err != nil {
		if derr := destroy("state write failed"); derr != nil {
			return derr
		}
		return err
	}
	if err := envfile.Write(opt.EnvPath, envfile.Endpoint{BaseURL: baseURL, APIKey: apiKey, Model: servedName(m)}); err != nil {
		if derr := destroy("env write failed"); derr != nil {
			return derr
		}
		return err
	}

	fmt.Fprintf(rt.out(), "\nendpoint ready\n")
	fmt.Fprintf(rt.out(), "OPENAI_BASE_URL=%s\n", baseURL)
	fmt.Fprintf(rt.out(), "OPENAI_API_KEY=%s\n", apiKey)
	fmt.Fprintf(rt.out(), "MODEL=%s\n", servedName(m))
	fmt.Fprintf(rt.out(), "wrote %s\n", opt.EnvPath)
	fmt.Fprintf(rt.out(), "tunnel is in the foreground; Ctrl-C destroys the instance\n")
	fmt.Fprintf(rt.out(), "in another terminal: source .env && vastly goose\n")

	if !opt.Hold {
		return nil
	}
	stopBeat := make(chan struct{})
	defer close(stopBeat)
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stopBeat:
				return
			case <-t.C:
				if tunnel != nil {
					_, _ = sshx.Run(tunnel.Client(), "touch /tmp/vastly-heartbeat", 5*time.Second)
				}
			}
		}
	}()
	for !lease.interrupted.Load() {
		time.Sleep(200 * time.Millisecond)
	}
	return rt.finishInterrupt(lease)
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
	Status string
}

func (e pullStallError) Error() string {
	if e.Reason == "" {
		return "image pull stalled"
	}
	return e.Reason
}

func (l *activeLease) setID(id int64) {
	l.mu.Lock()
	l.id = id
	l.mu.Unlock()
}

func (rt *Runtime) finishInterrupt(lease *activeLease) error {
	if err := rt.destroyLease(lease, "interrupt"); err != nil {
		return err
	}
	return fmt.Errorf("interrupted")
}

func (rt *Runtime) handleCreateFailure(opt UpOptions, f vast.Filter, offer vast.Offer, lease *activeLease, createErr error) error {
	if vast.IsAuthError(createErr) {
		_ = Clear()
		return createErr
	}
	if err := rt.reconcileLabel(lease); err != nil {
		return err
	}
	lease.mu.Lock()
	id := lease.id
	lease.mu.Unlock()
	if id != 0 {
		if derr := rt.destroyLease(lease, "unresolved create"); derr != nil {
			return derr
		}
		return fmt.Errorf("create was unresolved for offer %d: %v; rental was cleaned up", offer.ID, createErr)
	}
	if vast.IsCreateRetryable(createErr) {
		_ = Clear()
		fmt.Fprintf(rt.out(), "offer %d create failed: %v\n", offer.ID, createErr)
		return rt.retryNextHost(opt, f, offer, createErr.Error(), 0)
	}
	fmt.Fprintf(rt.err(), "create outcome is unresolved for label %s; run vastly down or check the Vast console\n", lease.label)
	return fmt.Errorf("unresolved create for label %s: %v", lease.label, createErr)
}

func (rt *Runtime) reconcileRecorded() error {
	st, err := Load()
	if err != nil {
		return err
	}
	if st == nil || (st.InstanceID == 0 && st.Label == "") {
		return nil
	}
	list, err := rt.Vast.ListInstances()
	if err != nil {
		return fmt.Errorf("unresolved rental recorded; inventory is unknown: %v; run vastly down or check the Vast console", err)
	}
	var matches []vast.Instance
	for _, inst := range list {
		if st.InstanceID != 0 && inst.ID == st.InstanceID {
			matches = append(matches, inst)
			continue
		}
		if st.InstanceID == 0 && st.Label != "" && inst.Label == st.Label {
			matches = append(matches, inst)
		}
	}
	if len(matches) == 0 {
		return Clear()
	}
	if len(matches) > 1 {
		return fmt.Errorf("unresolved rental matches %d instances; run vastly down --all or check the Vast console", len(matches))
	}
	id := matches[0].ID
	fmt.Fprintf(rt.out(), "reconciling recorded instance %d\n", id)
	if err := rt.Vast.DestroyInstance(id); err != nil && !vast.IsGone(err) {
		return fmt.Errorf("could not destroy recorded instance %d: %v; run vastly down or check the Vast console", id, err)
	}
	if err := rt.verifyGone(id); err != nil {
		return err
	}
	return Clear()
}

func (rt *Runtime) reconcileLabel(lease *activeLease) error {
	lease.mu.Lock()
	label := lease.label
	id := lease.id
	lease.mu.Unlock()
	if id != 0 || label == "" {
		return nil
	}
	list, err := rt.Vast.ListInstances()
	if err != nil {
		fmt.Fprintf(rt.err(), "could not look up instance labeled %s: %v; run vastly down or check the Vast console\n", label, err)
		return fmt.Errorf("unresolved create for label %s: %v", label, err)
	}
	for _, inst := range list {
		if inst.Label == label {
			lease.setID(inst.ID)
			_ = Save(&State{InstanceID: inst.ID, Label: label, Model: lease.model, Backend: lease.backend, APIKey: lease.apiKey})
			return nil
		}
	}
	return nil
}

func (rt *Runtime) destroyLease(lease *activeLease, reason string) error {
	if err := rt.reconcileLabel(lease); err != nil {
		return err
	}
	lease.mu.Lock()
	id := lease.id
	label := lease.label
	lease.mu.Unlock()
	if id == 0 {
		if label != "" {
			list, err := rt.Vast.ListInstances()
			if err != nil {
				return fmt.Errorf("unresolved create for label %s: inventory unknown: %v", label, err)
			}
			for _, inst := range list {
				if inst.Label == label {
					lease.setID(inst.ID)
					id = inst.ID
					break
				}
			}
			if id == 0 {
				return fmt.Errorf("unresolved create for label %s: instance not yet visible; recovery record kept", label)
			}
		} else {
			_ = Clear()
			return nil
		}
	}
	fmt.Fprintf(rt.err(), "destroying instance %d (%s)\n", id, reason)
	if err := rt.Vast.DestroyInstance(id); err != nil && !vast.IsGone(err) {
		fmt.Fprintf(rt.err(), "destroy failed for instance %d: %v; run vastly down or check the Vast console\n", id, err)
		_ = Save(&State{InstanceID: id, Label: label, Model: lease.model, Backend: lease.backend, APIKey: lease.apiKey})
		return fmt.Errorf("destroy failed for instance %d: %w", id, err)
	}
	if err := rt.verifyGone(id); err != nil {
		fmt.Fprintf(rt.err(), "%v\n", err)
		_ = Save(&State{InstanceID: id, Label: label, Model: lease.model, Backend: lease.backend, APIKey: lease.apiKey})
		return err
	}
	_ = Clear()
	if lease.envPath != "" {
		if err := envfile.RemoveEndpoint(lease.envPath); err != nil {
			return err
		}
	}
	return nil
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
	retry.Yes = true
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
	prog.line(pullPhase(inst.ActualStatus, inst.StatusMsg), false)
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

func (rt *Runtime) waitHealthy(id int64, baseURL, apiKey string, deadline time.Time, m catalog.Model, client *ssh.Client, minMBps float64, maxETA time.Duration, stall *StallWatch, verbose bool) error {
	clientWait := 3 * time.Second
	var last error
	var lastInst *vast.Instance
	prog := newProgressPrinter(rt.out())
	defer prog.done()
	total := catalog.DownloadBytes(m)
	tracker := NewSpeedTrackerFor(total)
	duFailed := false
	loading := false
	for time.Now().Before(deadline) {
		if rt.Interrupt != nil {
			select {
			case <-rt.Interrupt:
				return fmt.Errorf("interrupted")
			default:
			}
		}
		if inst, err := rt.Vast.GetInstance(id); err == nil {
			lastInst = inst
			if fatal := rt.fatalFromInstance(inst); fatal != "" {
				rt.dumpPullFailure(id, inst)
				return fatalInstanceError(fatal)
			}
			st := strings.ToLower(inst.ActualStatus)
			if st == "exited" || st == "unknown" || st == "offline" {
				rt.dumpPullFailure(id, inst)
				return fmt.Errorf("instance entered status %s", inst.ActualStatus)
			}
			if st != "running" {
				rt.showPull(prog, inst, verbose)
				if stalled, reason := stall.Observe(time.Now(), inst.ActualStatus, inst.StatusMsg); stalled {
					rt.dumpPullFailure(id, inst)
					return pullStallError{Reason: reason, Status: inst.StatusMsg}
				}
			}
		}
		if err := probeModels(baseURL, apiKey); err == nil {
			prog.line("ready", true)
			return nil
		} else {
			last = err
		}
		if client != nil {
			_, _ = sshx.Run(client, "touch /tmp/vastly-heartbeat", 5*time.Second)
		}
		if client != nil && !duFailed && total > 0 {
			n, err := measureDownload(client)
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
		} else if loading || client == nil || duFailed {
			prog.line("loading into GPU", false)
		}
		time.Sleep(clientWait)
	}
	rt.dumpPullFailure(id, lastInst)
	if last == nil {
		last = fmt.Errorf("health timeout")
	}
	return last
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
		return hit + ": " + strings.TrimSpace(inst.StatusMsg)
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

func probeModels(baseURL, apiKey string) error {
	return WaitModelsOnce(baseURL, apiKey)
}

func (rt *Runtime) waitRunning(id int64, deadline time.Time, stall *StallWatch, verbose bool) (*vast.Instance, error) {
	prog := newProgressPrinter(rt.out())
	defer prog.done()
	var lastInst *vast.Instance
	for time.Now().Before(deadline) {
		if rt.Interrupt != nil {
			select {
			case <-rt.Interrupt:
				return nil, fmt.Errorf("interrupted")
			default:
			}
		}
		inst, err := rt.Vast.GetInstance(id)
		if err != nil {
			time.Sleep(5 * time.Second)
			continue
		}
		lastInst = inst
		if fatal := rt.fatalFromInstance(inst); fatal != "" {
			rt.dumpPullFailure(id, inst)
			return nil, fatalInstanceError(fatal)
		}
		st := strings.ToLower(inst.ActualStatus)
		switch st {
		case "running":
			prog.line("image: running", true)
			return inst, nil
		case "exited", "unknown", "offline":
			rt.dumpPullFailure(id, inst)
			return nil, fmt.Errorf("instance entered status %s", inst.ActualStatus)
		}
		rt.showPull(prog, inst, verbose)
		if stalled, reason := stall.Observe(time.Now(), inst.ActualStatus, inst.StatusMsg); stalled {
			rt.dumpPullFailure(id, inst)
			return nil, pullStallError{Reason: reason, Status: inst.StatusMsg}
		}
		time.Sleep(5 * time.Second)
	}
	rt.dumpPullFailure(id, lastInst)
	return nil, fmt.Errorf("timed out waiting for instance %d", id)
}

var verifyGoneWait = 15 * time.Second

func (rt *Runtime) verifyGone(id int64) error {
	deadline := time.Now().Add(verifyGoneWait)
	var last error
	for time.Now().Before(deadline) {
		gone, err := rt.instanceGone(id)
		if err != nil {
			last = err
		} else if gone {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	if last != nil {
		return fmt.Errorf("could not verify instance %d deletion: %v; run vastly down or check the Vast console", id, last)
	}
	return fmt.Errorf("instance %d still present after destroy; run vastly down or check the Vast console", id)
}

func (rt *Runtime) stopSession() error {
	if !upProcessAlive() {
		return nil
	}
	_ = SignalUp()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if !upProcessAlive() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

func (rt *Runtime) instanceGone(id int64) (bool, error) {
	list, err := rt.Vast.ListInstances()
	if err != nil {
		return false, err
	}
	for _, inst := range list {
		if inst.ID != id {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(inst.ActualStatus), "destroyed") {
			return true, nil
		}
		return false, nil
	}
	return true, nil
}

func (rt *Runtime) ensureSSHKey(pub string) error {
	keys, err := rt.Vast.ListSSHKeys()
	if err != nil {
		// Some accounts return a different shape; try to create anyway.
		return rt.Vast.CreateSSHKey(pub)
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
	st, _ := Load()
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
		if st != nil && st.InstanceID == inst.ID && st.DPHTotal > 0 {
			price = st.DPHTotal
		}
		fmt.Fprintf(rt.out(), "instance %d  %s  %s  $%.3f/hr incl. storage  spent~$%.3f  %s\n",
			inst.ID, inst.Label, inst.ActualStatus, price, cost, inst.GPUName)
		if st != nil && st.InstanceID == inst.ID {
			fmt.Fprintf(rt.out(), "  endpoint %s  model %s\n", st.BaseURL, st.Model)
		}
	}
	if n == 0 {
		fmt.Fprintf(rt.out(), "no vastly instances\n")
		return nil
	}
	if !upProcessAlive() {
		fmt.Fprintf(rt.out(), "warning: no running local up process; a vastly instance may be orphaned. Run vastly down.\n")
	}
	return nil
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
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid <= 0 {
		return false
	}
	return processAlive(pid)
}

func (rt *Runtime) Down(all bool) error {
	return rt.DownID(all, 0)
}

func (rt *Runtime) DownID(all bool, wantID int64) error {
	list, err := rt.Vast.ListInstances()
	if err != nil {
		fmt.Fprintf(rt.err(), "could not verify instances: %v; run vastly down or check the Vast console\n", err)
		return err
	}
	st, _ := Load()
	stoppedSession := false
	var ids []int64
	if wantID != 0 {
		if all {
			return fmt.Errorf("down <id> cannot be combined with --all")
		}
		found := false
		for _, inst := range list {
			if inst.ID != wantID {
				continue
			}
			found = true
			if !vast.IsVastlyLabel(inst.Label) {
				return fmt.Errorf("instance %d is not a vastly instance", wantID)
			}
			ids = append(ids, inst.ID)
		}
		if !found {
			return fmt.Errorf("instance %d not found", wantID)
		}
		if st != nil && st.InstanceID == wantID && upProcessAlive() {
			stoppedSession = true
			if err := rt.stopSession(); err != nil {
				return err
			}
		}
	} else if all {
		for _, inst := range list {
			if vast.IsVastlyLabel(inst.Label) {
				ids = append(ids, inst.ID)
			}
		}
	} else {
		for _, inst := range list {
			if !vast.IsVastlyLabel(inst.Label) {
				continue
			}
			if st != nil && st.InstanceID != 0 && inst.ID != st.InstanceID {
				continue
			}
			if st != nil && st.InstanceID == 0 && st.Label != "" && inst.Label != st.Label {
				continue
			}
			ids = append(ids, inst.ID)
		}
		if len(ids) > 1 {
			return fmt.Errorf("multiple vastly instances %v; use vastly down <id> or vastly down --all", ids)
		}
		if len(ids) == 1 && upProcessAlive() {
			stoppedSession = true
			if err := rt.stopSession(); err != nil {
				return err
			}
		}
	}
	if all {
		_ = SignalUp()
	}
	if len(ids) == 0 {
		fmt.Fprintf(rt.out(), "nothing to destroy\n")
		_ = Clear()
		return nil
	}
	if stoppedSession && st != nil && st.InstanceID != 0 && len(ids) == 1 && ids[0] == st.InstanceID {
		deadline := time.Now().Add(8 * time.Second)
		for {
			gone, err := rt.instanceGone(ids[0])
			if err == nil && gone {
				fmt.Fprintf(rt.out(), "stopped session; instance %d destroyed\n", ids[0])
				_ = Clear()
				if err := envfile.RemoveEndpoint(".env"); err != nil {
					return err
				}
				return nil
			}
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	for _, id := range ids {
		fmt.Fprintf(rt.out(), "destroying %d\n", id)
		if err := rt.Vast.DestroyInstance(id); err != nil && !vast.IsGone(err) {
			fmt.Fprintf(rt.err(), "destroy failed for instance %d: %v; run vastly down or check the Vast console\n", id, err)
			return err
		}
		if err := rt.verifyGone(id); err != nil {
			return err
		}
		fmt.Fprintf(rt.out(), "destroyed %d\n", id)
	}
	_ = Clear()
	if err := envfile.RemoveEndpoint(".env"); err != nil {
		return err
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
	var b [4]byte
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

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
