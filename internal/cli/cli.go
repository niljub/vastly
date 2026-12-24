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
	"github.com/niljub/vastly/internal/session"
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vram"
	"github.com/spf13/cobra"
)

func Run(args []string, version string) int {
	root := newRoot(version)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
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
	root.AddCommand(modelsCmd(), priceCmd(), upCmd(), statusCmd(), downCmd(), gooseCmd())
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
				fmt.Printf("%-28s %-10s %s\n", m.Name, extra, m.Repo)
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
		tier, ok := hf.FindTier(tiers, quant)
		if !ok {
			return fmt.Errorf("unknown quant %q", quant)
		}
		m.Quant = tier.Name
		m.FileBytes = tier.Bytes
		m.HFFile = hf.FirstShard(tier.Files)
		for _, f := range tier.Files {
			m.Files = append(m.Files, f.Path)
		}
		if info.GGUF != nil {
			m.Architecture = info.GGUF.Architecture
		}
		if meta, err := client.ReadGGUFMeta(repo, m.HFFile); err == nil && meta != nil {
			if meta.Architecture != "" {
				m.Architecture = meta.Architecture
			}
			m.Layers = meta.Layers
			m.KVHeads = meta.KVHeads
			m.HeadDim = meta.HeadDim
			m.MaxContext = meta.MaxContext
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
	}
	if m.MaxContext > 0 && m.DefaultContext > m.MaxContext {
		m.DefaultContext = m.MaxContext
	}
	if warn := backend.WarnUnsupported(m.Backend, m.Architecture); warn != "" {
		_, _ = fmt.Fprintf(os.Stderr, "warning: %s\n", warn)
	}
	est := session.EstimateVRAM(m, m.DefaultContext)
	fmt.Printf("added %s  backend=%s  vram≈%d MB\n", m.Name, m.Backend, est.TotalMB)
	return catalog.Add(m)
}

func priceCmd() *cobra.Command {
	var context int
	var maxPrice float64
	var backendOverride string
	cmd := &cobra.Command{
		Use:   "price <model>",
		Short: "Show the live Vast.ai price range for a model",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := catalog.Lookup(args[0])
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
			rt, err := runtime()
			if err != nil {
				return err
			}
			pr, est, err := rt.Price(m, context, maxPrice)
			if err != nil {
				return err
			}
			session.PrintPrice(os.Stdout, m, est, pr, maxPrice)
			if pr.Count == 0 {
				return fmt.Errorf("no live offers fit this model under $%.2f/hr", maxPrice)
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&context, "context", 0, "context length for VRAM estimate")
	cmd.Flags().Float64Var(&maxPrice, "max-price", config.DefaultMaxPrice, "max $/hr including storage")
	cmd.Flags().StringVar(&backendOverride, "backend", "", "vllm or llamacpp")
	return cmd
}

func upCmd() *cobra.Command {
	var context int
	var maxPrice float64
	var backendOverride string
	var yes bool
	var direct bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "up <model>",
		Short: "Rent a GPU, serve the model, write .env, keep the tunnel open",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := catalog.Lookup(args[0])
			if err != nil {
				return err
			}
			rt, err := runtime()
			if err != nil {
				return err
			}
			return rt.Up(session.UpOptions{
				Model:    m,
				Context:  context,
				MaxPrice: maxPrice,
				Backend:  backendOverride,
				Yes:      yes,
				Direct:   direct,
				Timeout:  timeout,
				EnvPath:  ".env",
				Hold:     !direct,
			})
		},
	}
	cmd.Flags().IntVar(&context, "context", 0, "context length")
	cmd.Flags().Float64Var(&maxPrice, "max-price", config.DefaultMaxPrice, "max $/hr including storage")
	cmd.Flags().StringVar(&backendOverride, "backend", "", "vllm or llamacpp")
	cmd.Flags().BoolVar(&yes, "yes", false, "rent without confirmation")
	cmd.Flags().BoolVar(&direct, "direct", false, "expose a public port instead of an SSH tunnel")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Minute, "give up and destroy if the endpoint is not ready")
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
		Use:   "down",
		Short: "Destroy the current vastly instance (or all with --all)",
		RunE: func(cmd *cobra.Command, args []string) error {
			rt, err := runtime()
			if err != nil {
				return err
			}
			return rt.Down(all)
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

func runtime() (*session.Runtime, error) {
	key, err := config.VastAPIKey()
	if err != nil {
		return nil, err
	}
	return &session.Runtime{Vast: vast.New(config.VastBaseURL(), key)}, nil
}
