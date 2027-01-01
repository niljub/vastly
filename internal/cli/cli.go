package cli

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/niljub/vastly/internal/backend"
	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/config"
	"github.com/niljub/vastly/internal/envfile"
	"github.com/niljub/vastly/internal/hf"
	"github.com/niljub/vastly/internal/launch"
	"github.com/niljub/vastly/internal/picker"
	"github.com/niljub/vastly/internal/session"
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vram"
	"github.com/spf13/cobra"
)

func Run(args []string, version string) int {
	root := newRoot(version)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, redactCLI(err.Error()))
		return 1
	}
	return 0
}

func newRoot(version string) *cobra.Command {
	root := &cobra.Command{
		Use:           "vastly",
		Short:         "Rent a Vast.ai GPU, serve a model, get one OpenAI-compatible endpoint",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version,
	}
	root.AddCommand(modelsCmd(), priceCmd(), upCmd(), lsCmd(), statusCmd(), downCmd(), gooseCmd(), hostsCmd())
	return root
}

func modelsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "models",
		Short: "List shipped and user-added models",
		RunE: func(cmd *cobra.Command, args []string) error {
			all, err := catalog.All()
			if err != nil {
				return err
			}
			tools, err := catalog.LoadToolIndex()
			if err != nil {
				fmt.Fprintf(os.Stderr, "warning: cannot load measured tool results: %v\n", err)
			}
			for _, m := range all {
				extra := m.Backend
				if m.Quant != "" {
					extra += "  " + m.Quant
				}
				fmt.Printf("%-28s %-18s %-12s %s\n", m.Name, extra, tools.Status(m), m.Repo)
			}
			return nil
		},
	}
	cmd.AddCommand(modelsAddCmd())
	return cmd
}

func modelsAddCmd() *cobra.Command {
	var quant string
	var context int
	var name string
	var replace bool
	cmd := &cobra.Command{
		Use:   "add <huggingface url or id>",
		Short: "Pin a public Hugging Face model to its current commit",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return addModel(cmd.Context(), args[0], name, quant, context, replace)
		},
	}
	cmd.Flags().StringVar(&quant, "quant", "", "GGUF quant tier")
	cmd.Flags().IntVar(&context, "context", 0, "context length used for VRAM estimate")
	cmd.Flags().StringVar(&name, "name", "", "local model name")
	cmd.Flags().BoolVar(&replace, "replace", false, "replace an existing user alias with this pinned model")
	return cmd
}

func addModel(ctx context.Context, input, name, quant string, context int, replace bool) error {
	if context < 0 {
		return fmt.Errorf("--context must be nonnegative")
	}
	if name != "" && (!catalog.ValidName(name) || strings.Contains(name, "/")) {
		return fmt.Errorf("invalid local model name %q", name)
	}

	repo, err := hf.ParseRepo(input)
	if err != nil {
		return err
	}
	snap, err := hf.PublicSnapshot(ctx, repo, "")
	if err != nil {
		return err
	}
	tree, info := snap.Tree, snap.Info
	hasGGUF := hf.HasGGUF(info, tree)
	hasST := hf.HasSafetensors(info, tree)
	be, err := backend.Select(hasGGUF, hasST, "")
	if err != nil {
		return err
	}
	if context <= 0 {
		context = config.DefaultContext
	}
	m := catalog.Model{
		Repo:           repo,
		Backend:        be,
		DefaultContext: context,
	}
	if name == "" {
		m.Name = catalog.ShortName(repo)
	} else {
		m.Name = name
	}

	if be == backend.LlamaCPP {
		tiers := hf.ListQuantTiers(tree)
		if len(tiers) == 0 {
			return fmt.Errorf("no GGUF quant tiers found in %s", repo)
		}
		if quant == "" {
			if stdinIsTTY() {
				fmt.Println("quant tiers:")
				for i, t := range tiers {
					fmt.Printf("  %d) %-16s %s\n", i+1, t.Name, vram.FormatGB(t.Bytes))
				}
				fmt.Print("pick a tier number or name: ")
				line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
				line = strings.TrimSpace(line)
				if n, err := strconv.Atoi(line); err == nil && n >= 1 && n <= len(tiers) {
					quant = tiers[n-1].Name
				} else {
					quant = line
				}
			}
			if quant == "" {
				if t, ok := hf.DefaultTier(tiers); ok {
					quant = t.Name
					fmt.Printf("no --quant given; using default tier %s\n", quant)
				} else {
					return fmt.Errorf("%s", nonTTYQuantError(tiers))
				}
			}
		}
		tier, ok := hf.FindTier(tiers, quant)
		if !ok {
			return fmt.Errorf("unknown quant %q", quant)
		}
		m.Quant = tier.Name
		if name == "" {
			m.Name = catalog.Alias(repo, tier.Name)
		}
	} else if quant != "" {
		return fmt.Errorf("--quant requires a GGUF tier")
	}
	if catalog.ReservedName(m.Name) {
		return fmt.Errorf("name %q is reserved for a shipped model", m.Name)
	}
	if existing, ok := catalog.FindExisting(m.Repo, m.Quant); ok && (!replace || !strings.EqualFold(existing.Name, m.Name)) {
		return fmt.Errorf("model already exists as %s (%s %s)", existing.Name, existing.Repo, existing.Quant)
	}
	m, err = snap.Resolve(m, 0, 0)
	if err != nil {
		return err
	}
	if err := catalog.SaveModel(m, replace); err != nil {
		return err
	}
	if warn := backend.WarnUnsupported(m.Backend, m.Architecture); warn != "" {
		_, _ = fmt.Fprintf(os.Stderr, "warning: %s\n", warn)
	}
	est := session.EstimateVRAM(m, m.DefaultContext)
	fmt.Printf("added %s  backend=%s  vram≈%d MB\n", m.Name, m.Backend, est.TotalMB)
	return nil
}

func stdinIsTTY() bool {
	if os.Getenv("VASTLY_NONINTERACTIVE") == "1" {
		return false
	}
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

func nonTTYQuantError(tiers []hf.QuantTier) string {
	var b strings.Builder
	b.WriteString("stdin is not a terminal; pass --quant with one of: ")
	for i, t := range tiers {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(t.Name)
	}
	return b.String()
}

type offerFlags struct {
	minComputeCap   int
	minCUDA         float64
	minMemBW        float64
	minReliability  float64
	minInetDown     float64
	allowUnverified bool
	allowARM        bool
	allowCMP        bool
	datacenterOnly  bool
	minRealDown     float64
}

func addOfferFlags(cmd *cobra.Command, f *offerFlags) {
	cmd.Flags().IntVar(&f.minComputeCap, "min-compute-cap", 0, "minimum CUDA compute capability x100 (0 = backend default)")
	cmd.Flags().Float64Var(&f.minCUDA, "min-cuda", 0, "minimum cuda_max_good (0 = required by the backend image)")
	cmd.Flags().Float64Var(&f.minMemBW, "min-mem-bw", 400, "minimum GPU memory bandwidth GB/s")
	cmd.Flags().Float64Var(&f.minReliability, "min-reliability", 0.98, "minimum reliability2")
	cmd.Flags().Float64Var(&f.minInetDown, "min-inet-down", 200, "minimum host download speed in Mb/s")
	cmd.Flags().BoolVar(&f.allowUnverified, "allow-unverified", false, "include unverified hosts")
	cmd.Flags().BoolVar(&f.allowARM, "allow-arm", false, "include non-amd64 hosts")
	cmd.Flags().BoolVar(&f.allowCMP, "allow-cmp", false, "include CMP mining cards")
	cmd.Flags().BoolVar(&f.datacenterOnly, "datacenter-only", false, "only consider datacenter hosts")
}

func (f offerFlags) filter(backend string, maxPrice float64) vast.Filter {
	out := vast.DefaultFilter(backend)
	out.MaxPrice = maxPrice
	if f.minComputeCap > 0 {
		out.MinComputeCap = f.minComputeCap
	}
	if f.minCUDA > 0 {
		out.MinCUDA = f.minCUDA
	}
	out.MinMemBW = f.minMemBW
	out.MinReliability = f.minReliability
	out.MinInetDownMbps = f.minInetDown
	out.MinRealDownMBps = f.minRealDown
	if out.MinRealDownMBps == 0 {
		out.MinRealDownMBps = 30
	}
	out.RequireVerified = !f.allowUnverified
	if f.allowARM {
		out.CPUArch = ""
	}
	out.AllowCMP = f.allowCMP
	out.DatacenterOnly = f.datacenterOnly
	return out
}

func (f offerFlags) validate(maxPrice float64, contextLength, disk int) error {
	if maxPrice <= 0 || math.IsNaN(maxPrice) || math.IsInf(maxPrice, 0) {
		return fmt.Errorf("--max-price must be a positive, finite hourly rate")
	}
	if contextLength < 0 || disk < 0 || f.minComputeCap < 0 {
		return fmt.Errorf("context, disk and compute capability must be nonnegative")
	}
	for _, v := range []float64{f.minInetDown, f.minCUDA, f.minMemBW, f.minReliability, f.minRealDown} {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("host thresholds must be finite and nonnegative")
		}
	}
	if f.minReliability > 1 {
		return fmt.Errorf("--min-reliability must be at most 1")
	}
	return nil
}

func priceCmd() *cobra.Command {
	var context int
	var maxPrice float64
	var backendOverride string
	var flags offerFlags
	var disk int
	var quant string
	cmd := &cobra.Command{
		Use:   "price <model>",
		Short: "Show the live Vast.ai price range for a model",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := flags.validate(maxPrice, context, disk); err != nil {
				return err
			}
			m, err := catalog.LookupSpec(args[0], quant)
			if err != nil {
				return err
			}
			m, err = hf.Prepare(cmd.Context(), m, backendOverride, context, disk)
			if err != nil {
				return err
			}
			rt, err := runtime()
			if err != nil {
				return err
			}
			f := flags.filter(m.Backend, maxPrice)
			if m.Backend == backend.VLLM {
				f.VRAMUsable = 0.90
			}
			f.DiskGB = launch.ResolveDiskGB(m, disk)
			pr, est, err := rt.Price(m, context, f)
			if err != nil {
				return err
			}
			session.PrintPrice(os.Stdout, m, est, pr, maxPrice, f.DiskGB)
			if pr.Count == 0 {
				return fmt.Errorf("no live offers fit this model under $%g/hr", maxPrice)
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&context, "context", 0, "context length for VRAM estimate")
	cmd.Flags().Float64Var(&maxPrice, "max-price", config.DefaultMaxPrice, "maximum hourly quote for requested allocation, excluding transfer charges")
	cmd.Flags().StringVar(&backendOverride, "backend", "", "vllm or llamacpp")
	cmd.Flags().IntVar(&disk, "disk", 0, "requested disk size in GB (0 = automatic)")
	cmd.Flags().StringVar(&quant, "quant", "", "quant tier when the argument is a repo with several entries")
	addOfferFlags(cmd, &flags)
	return cmd
}

func upCmd() *cobra.Command {
	var context int
	var maxPrice float64
	var backendOverride string
	var yes bool
	var mode string
	var usable time.Duration
	var replaceID int64
	var envPath string
	var timeout time.Duration
	var flags offerFlags
	var disk int
	var verbose bool
	var pullStall time.Duration
	var pullTimeout time.Duration
	var quant string
	cmd := &cobra.Command{
		Use:   "up <model>",
		Short: "Rent a GPU and keep its OpenAI-compatible endpoint open",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := flags.validate(maxPrice, context, disk); err != nil {
				return err
			}
			m, err := catalog.LookupSpec(args[0], quant)
			if err != nil {
				return err
			}
			if usable <= 0 {
				return fmt.Errorf("--duration must be positive")
			}
			if mode != "auto" && mode != "off" && mode != "plain" {
				return fmt.Errorf("--picker must be auto, off or plain")
			}
			if yes && mode == "plain" {
				return fmt.Errorf("--picker plain requires confirmation and cannot be combined with --yes")
			}
			if flags.minRealDown <= 0 || timeout <= 0 || pullStall <= 0 || pullTimeout <= 0 {
				return fmt.Errorf("speed thresholds and timeouts must be positive")
			}
			if cmd.Flags().Changed("replace-id") && replaceID <= 0 {
				return fmt.Errorf("--replace-id must be a positive instance id")
			}
			be := m.Backend
			if backendOverride != "" {
				b, err := backend.Normalize(backendOverride)
				if err != nil {
					return err
				}
				if b != "" && b != be {
					return fmt.Errorf("backend %s does not match the selected %s artifacts", b, be)
				}
			}
			rt, err := runtime()
			if err != nil {
				return err
			}
			rt.Stdin, rt.Stdout, rt.Stderr = cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
			return rt.Up(session.UpOptions{
				Pick: picker.New(mode, rt.Stdin, rt.Stdout), Usable: usable,
				Model:           m,
				Context:         context,
				MaxPrice:        maxPrice,
				Backend:         backendOverride,
				Yes:             yes,
				ReplaceID:       replaceID,
				Timeout:         timeout,
				EnvPath:         envPath,
				Hold:            true,
				Filter:          flags.filter(be, maxPrice),
				DiskGB:          disk,
				MinRealDownMBps: flags.minRealDown,
				Verbose:         verbose,
				PullStall:       pullStall,
				PullTimeout:     pullTimeout,
			})
		},
	}
	cmd.Flags().IntVar(&context, "context", 0, "context length")
	cmd.Flags().Float64Var(&maxPrice, "max-price", config.DefaultMaxPrice, "maximum hourly quote for requested allocation, excluding transfer charges")
	cmd.Flags().StringVar(&backendOverride, "backend", "", "vllm or llamacpp")
	cmd.Flags().DurationVar(&usable, "duration", time.Hour, "expected usable inference time for comparison only (e.g. 20m), not a shutdown timer")
	cmd.Flags().StringVar(&mode, "picker", "auto", "compare offers before confirmation: auto (terminal), plain (enter ID), off (automatic choice); --yes skips selection")
	cmd.Flags().BoolVar(&yes, "yes", false, "authorize initial and retry offers up to --max-price without prompting")
	cmd.Flags().StringVar(&envPath, "env-file", "", "write settings to this dotenv file (default: private endpoint.env in the Vastly config directory)")
	cmd.Flags().Int64Var(&replaceID, "replace-id", 0, "destroy this previously recorded instance after verifying it has no active local session")
	cmd.Flags().DurationVar(&timeout, "timeout", 45*time.Minute, "overall startup deadline across all attempts")
	cmd.Flags().IntVar(&disk, "disk", 0, "requested disk size in GB (0 = automatic)")
	cmd.Flags().Float64Var(&flags.minRealDown, "min-real-down", 30, "minimum measured MB/s for cached hosts and sustained download windows")
	cmd.Flags().BoolVar(&verbose, "verbose", false, "show raw image-pull and container status output")
	cmd.Flags().DurationVar(&pullStall, "pull-stall", 15*time.Minute, "switch hosts if image status stops changing for this long")
	cmd.Flags().DurationVar(&pullTimeout, "pull-timeout", 25*time.Minute, "switch hosts if the image pull lasts longer than this")
	cmd.Flags().StringVar(&quant, "quant", "", "quant tier when the argument is a repo with several entries")
	addOfferFlags(cmd, &flags)
	return cmd
}

func hostsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hosts",
		Short: "Show remembered host download speeds",
		RunE: func(cmd *cobra.Command, args []string) error {
			recs, err := session.LoadHosts()
			if err != nil {
				return err
			}
			if len(recs) == 0 {
				fmt.Println("no remembered hosts")
				return nil
			}
			for _, h := range recs {
				speed := fmt.Sprintf("%.1f MB/s", h.MBps)
				if h.MBps <= 0 {
					speed = "stalled"
				}
				fmt.Printf("machine %d  host %d  %s  %s\n", h.MachineID, h.HostID, speed, h.MeasuredAt.Format(time.RFC3339))
			}
			return nil
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "clear",
		Short: "Forget remembered host download speeds",
		RunE: func(cmd *cobra.Command, args []string) error {
			return session.ClearHosts()
		},
	})
	return cmd
}

func lsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List every active Vast.ai instance and whether vastly manages it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			rt, err := runtime()
			if err != nil {
				return err
			}
			return rt.List()
		},
	}
}

func statusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show vastly instances, cost so far, and endpoint",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			rt, err := runtime()
			if err != nil {
				return err
			}
			return rt.Status()
		},
	}
}

func downCmd() *cobra.Command {
	var all, yes, forget bool
	cmd := &cobra.Command{
		Use:   "down [id]",
		Short: "Destroy the current vastly instance (or all with --all)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rt, err := runtime()
			if err != nil {
				return err
			}
			var id int64
			if len(args) == 1 {
				n, err := strconv.ParseInt(args[0], 10, 64)
				if err != nil || n <= 0 {
					return fmt.Errorf("invalid instance id %q", args[0])
				}
				id = n
			}
			if forget {
				if all || yes || id != 0 {
					return fmt.Errorf("--forget takes no ID and cannot be combined with --all or --yes")
				}
				rt.Stdin, rt.Stdout, rt.Stderr = cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
				return rt.Forget()
			}
			if !yes {
				rt.ConfirmAll = func(ids []int64) error {
					fmt.Fprintf(cmd.OutOrStdout(), "destroy all these instances %v? [y/N] ", ids)
					answer, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
					switch strings.ToLower(strings.TrimSpace(answer)) {
					case "yes", "y":
						return nil
					}
					return fmt.Errorf("cancelled")
				}
			}
			return rt.DownID(all, id)
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm --all without prompting")
	cmd.Flags().BoolVar(&all, "all", false, "destroy every instance labeled vastly-*")
	cmd.Flags().BoolVar(&forget, "forget", false, "drop the lease record without destroying anything, after checking the Vast console")
	return cmd
}

func gooseCmd() *cobra.Command {
	return &cobra.Command{
		Use:                "goose",
		Short:              "Launch goose against the current endpoint via env vars",
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep, err := loadEndpoint()
			if err != nil {
				return err
			}
			host := strings.TrimSuffix(ep.BaseURL, "/")
			host = strings.TrimSuffix(host, "/v1")
			if m, err := catalog.Lookup(ep.Model); err == nil && catalog.ToolsStatus(m) == catalog.ToolsUnreliable {
				fmt.Fprintf(os.Stderr, "warning: %s tools are unreliable; goose may print tool calls instead of running them. Prefer a model marked tools ok.\n", m.Name)
			}
			goose, err := exec.LookPath("goose")
			if err != nil {
				return fmt.Errorf("goose not found on PATH")
			}
			c := exec.Command(goose, args...)
			c.Stdin = os.Stdin
			c.Stdout = os.Stdout
			c.Stderr = os.Stderr
			c.Env = append(gooseEnv(os.Environ()),
				"GOOSE_PROVIDER=openai",
				"GOOSE_MODEL="+ep.Model,
				"OPENAI_API_KEY="+ep.APIKey,
				"OPENAI_HOST="+host,
				"OPENAI_BASE_PATH=v1/chat/completions",
				"OPENAI_BASE_URL="+ep.BaseURL,
			)
			return c.Run()
		},
	}
}

// Only the session-scoped endpoint key is needed by the local client.
func gooseEnv(parent []string) []string {
	env := make([]string, 0, len(parent))
	for _, pair := range parent {
		name, _, _ := strings.Cut(pair, "=")
		switch strings.ToUpper(name) {
		case "VAST_API_KEY", "VASTAI_API_KEY", "VASTLY_API_KEY", "CONTAINER_API_KEY", "HF_TOKEN", "HUGGING_FACE_HUB_TOKEN", "HUGGINGFACE_HUB_TOKEN", "OPENAI_API_KEY", "OPENAI_HOST", "OPENAI_BASE_URL", "OPENAI_BASE_PATH", "GOOSE_MODEL", "GOOSE_PROVIDER":
			continue
		}
		env = append(env, pair)
	}
	return env
}

func loadEndpoint() (envfile.Endpoint, error) {
	return session.CurrentEndpoint()
}

func redactCLI(s string) string {
	secrets := []string{os.Getenv("VAST_API_KEY"), os.Getenv("HF_TOKEN"), os.Getenv("HUGGING_FACE_HUB_TOKEN"), os.Getenv("OPENAI_API_KEY")}
	if key, err := config.VastAPIKey(); err == nil {
		secrets = append(secrets, key)
	}
	if st, err := session.Load(); err == nil && st != nil {
		secrets = append(secrets, st.APIKey)
	}
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}

func runtime() (*session.Runtime, error) {
	key, err := config.VastAPIKey()
	if err != nil {
		return nil, err
	}
	return &session.Runtime{Vast: vast.New(config.VastBaseURL(), key)}, nil
}
