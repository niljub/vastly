package cli

import (
	"bufio"
	"fmt"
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
	root.AddCommand(modelsCmd(), priceCmd(), upCmd(), statusCmd(), downCmd(), gooseCmd(), hostsCmd())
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
			for _, m := range all {
				extra := m.Backend
				if m.Quant != "" {
					extra += "  " + m.Quant
				}
				fmt.Printf("%-28s %-18s %-12s %s\n", m.Name, extra, catalog.ToolsStatus(m), m.Repo)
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
	cmd := &cobra.Command{
		Use:   "add <huggingface url or id>",
		Short: "Add a model from Hugging Face",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return addModel(args[0], name, quant, context)
		},
	}
	cmd.Flags().StringVar(&quant, "quant", "", "GGUF quant tier")
	cmd.Flags().IntVar(&context, "context", 0, "context length used for VRAM estimate")
	cmd.Flags().StringVar(&name, "name", "", "local model name")
	return cmd
}

func addModel(input, name, quant string, context int) error {
	repo, err := hf.ParseRepo(input)
	if err != nil {
		return err
	}
	client := hf.New(config.HFBaseURL(), config.HFToken())
	info, err := client.Model(repo)
	if err != nil {
		return err
	}
	tree, err := client.Tree(repo)
	if err != nil {
		return err
	}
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
		m.FileBytes = tier.Bytes
		m.HFFile = hf.FirstShard(tier.Files)
		for _, f := range tier.Files {
			m.Files = append(m.Files, f.Path)
		}
		if err := hf.RequireCompleteShards(m.Files); err != nil {
			return err
		}
		if info.GGUF != nil {
			m.Architecture = info.GGUF.Architecture
		}
		meta, err := client.ReadGGUFMeta(repo, m.HFFile)
		if err != nil {
			return fmt.Errorf("could not read GGUF metadata for %s: %w", m.HFFile, err)
		}
		if meta.Architecture != "" {
			m.Architecture = meta.Architecture
		}
		m.Layers = meta.Layers
		m.KVHeads = meta.KVHeads
		m.HeadDim = meta.HeadDim
		m.MaxContext = meta.MaxContext
		if m.Layers <= 0 || m.KVHeads <= 0 || m.HeadDim <= 0 {
			return fmt.Errorf("GGUF metadata for %s is missing layer or head dimensions", m.HFFile)
		}
	} else {
		cfg, err := client.Config(repo)
		if err != nil {
			return err
		}
		dtype, params := hf.DominantDType(info, cfg)
		m.DType = dtype
		m.ParamCount = params
		if len(cfg.Architectures) > 0 {
			m.Architecture = cfg.Architectures[0]
		} else {
			m.Architecture = cfg.ModelType
		}
		m.Layers = cfg.NumHiddenLayers
		m.KVHeads = hf.KVHeads(cfg)
		m.HeadDim = hf.HeadDim(cfg)
		m.MaxContext = cfg.MaxPositionEmbeddings
		m.ToolParser = backend.ToolParser(m.Architecture, cfg.ModelType, "")
		var weightBytes int64
		for _, e := range tree {
			if strings.HasSuffix(strings.ToLower(e.Path), ".safetensors") {
				weightBytes += e.Bytes()
				m.Files = append(m.Files, e.Path)
			}
		}
		if weightBytes > 0 {
			m.FileBytes = weightBytes
		} else if info.Safetensors != nil && info.Safetensors.TotalFileSize > 0 {
			m.FileBytes = info.Safetensors.TotalFileSize
		}
		if m.FileBytes <= 0 && m.ParamCount <= 0 {
			return fmt.Errorf("could not determine weight size for %s", repo)
		}
	}
	if m.MaxContext > 0 && m.DefaultContext > m.MaxContext {
		m.DefaultContext = m.MaxContext
	}
	if catalog.ReservedName(m.Name) {
		return fmt.Errorf("name %q is reserved for a shipped model", m.Name)
	}
	if existing, ok := catalog.FindExisting(m.Repo, m.Quant); ok {
		return fmt.Errorf("model already exists as %s (%s %s)", existing.Name, existing.Repo, existing.Quant)
	}
	if warn := backend.WarnUnsupported(m.Backend, m.Architecture); warn != "" {
		_, _ = fmt.Fprintf(os.Stderr, "warning: %s\n", warn)
	}
	est := session.EstimateVRAM(m, m.DefaultContext)
	fmt.Printf("added %s  backend=%s  vram≈%d MB\n", m.Name, m.Backend, est.TotalMB)
	return catalog.Add(m)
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
	cmd.Flags().Float64Var(&f.minCUDA, "min-cuda", 12.0, "minimum cuda_max_good")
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
	out.MinCUDA = f.minCUDA
	out.MinMemBW = f.minMemBW
	out.MinReliability = f.minReliability
	out.MinInetDownMbps = f.minInetDown
	out.RequireVerified = !f.allowUnverified
	if f.allowARM {
		out.CPUArch = ""
	}
	out.AllowCMP = f.allowCMP
	out.DatacenterOnly = f.datacenterOnly
	return out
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
			m, err := catalog.LookupSpec(args[0], quant)
			if err != nil {
				return err
			}
			if backendOverride != "" {
				b, err := backend.Normalize(backendOverride)
				if err != nil {
					return err
				}
				if b != "" {
					m.Backend = b
				}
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
				return fmt.Errorf("no live offers fit this model under $%.2f/hr", maxPrice)
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&context, "context", 0, "context length for VRAM estimate")
	cmd.Flags().Float64Var(&maxPrice, "max-price", config.DefaultMaxPrice, "max $/hr including storage")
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
	var timeout time.Duration
	var flags offerFlags
	var disk int
	var verbose bool
	var pullStall time.Duration
	var pullTimeout time.Duration
	var quant string
	cmd := &cobra.Command{
		Use:   "up <model>",
		Short: "Rent a GPU, serve the model, write .env, keep the tunnel open",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := catalog.LookupSpec(args[0], quant)
			if err != nil {
				return err
			}
			be := m.Backend
			if backendOverride != "" {
				b, err := backend.Normalize(backendOverride)
				if err != nil {
					return err
				}
				if b != "" {
					be = b
				}
			}
			rt, err := runtime()
			if err != nil {
				return err
			}
			return rt.Up(session.UpOptions{
				Model:           m,
				Context:         context,
				MaxPrice:        maxPrice,
				Backend:         backendOverride,
				Yes:             yes,
				Timeout:         timeout,
				EnvPath:         ".env",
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
	cmd.Flags().Float64Var(&maxPrice, "max-price", config.DefaultMaxPrice, "max $/hr including storage")
	cmd.Flags().StringVar(&backendOverride, "backend", "", "vllm or llamacpp")
	cmd.Flags().BoolVar(&yes, "yes", false, "rent without confirmation")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Minute, "give up and destroy if the endpoint is not ready")
	cmd.Flags().IntVar(&disk, "disk", 0, "requested disk size in GB (0 = automatic)")
	cmd.Flags().Float64Var(&flags.minRealDown, "min-real-down", 30, "minimum measured download speed in MB/s before switching hosts")
	cmd.Flags().BoolVar(&verbose, "verbose", false, "show raw image-pull and container status output")
	cmd.Flags().DurationVar(&pullStall, "pull-stall", 7*time.Minute, "switch hosts if image status stops changing for this long")
	cmd.Flags().DurationVar(&pullTimeout, "pull-timeout", 12*time.Minute, "switch hosts if the image pull lasts longer than this")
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

func statusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show vastly instances, cost so far, and endpoint",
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
	var all bool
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
			return rt.DownID(all, id)
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "destroy every instance labeled vastly-*")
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
			c.Env = append(os.Environ(),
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

func loadEndpoint() (envfile.Endpoint, error) {
	if ep, err := envfile.Read(".env"); err == nil {
		return ep, nil
	}
	st, err := session.Load()
	if err != nil {
		return envfile.Endpoint{}, err
	}
	if st == nil || st.BaseURL == "" {
		return envfile.Endpoint{}, fmt.Errorf("no endpoint found; run vastly up first")
	}
	return envfile.Endpoint{BaseURL: st.BaseURL, APIKey: st.APIKey, Model: st.Model}, nil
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
