package hf

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/niljub/vastly/internal/backend"
	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/config"
	"github.com/niljub/vastly/internal/launch"
	"github.com/niljub/vastly/internal/vram"
)

var (
	revisionRE = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
	repoRE     = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]*/[a-zA-Z0-9_][a-zA-Z0-9._-]*$`)
)

// Snapshot binds tree, configuration, selected files and startup to one immutable commit.
type Snapshot struct {
	client *Client
	Info   *ModelInfo
	Tree   []TreeEntry
}

func PublicSnapshot(ctx context.Context, repo, revision string) (*Snapshot, error) {
	if !repoRE.MatchString(repo) {
		return nil, fmt.Errorf("invalid model repo %q", repo)
	}
	c := New(config.HFBaseURL(), "")
	c.ctx = ctx
	if revision != "" {
		if !revisionRE.MatchString(revision) {
			return nil, fmt.Errorf("invalid model revision")
		}
		c.revision = revision
	}
	// No credentials are needed or forwarded. Allow public storage redirects
	// from Hugging Face, but never downgrade transport or leave a local mirror.
	c.HTTPClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		origin := via[0].URL
		sameHost := req.URL.Host == origin.Host
		publicMirror := origin.Host == "huggingface.co" && origin.Scheme == "https" && (strings.HasSuffix(req.URL.Hostname(), ".huggingface.co") || strings.HasSuffix(req.URL.Hostname(), ".hf.co"))
		if len(via) > 8 || req.URL.User != nil || req.URL.Scheme != origin.Scheme || (!sameHost && !publicMirror) {
			return fmt.Errorf("unexpected model artifact redirect")
		}
		return nil
	}
	info, err := c.Model(repo)
	if err != nil {
		return nil, err
	}
	if IsGated(info) || info.Private {
		return nil, fmt.Errorf("%s is gated or private; only public artifacts can be rented without forwarding a token", repo)
	}
	if !revisionRE.MatchString(info.SHA) || (revision != "" && info.SHA != revision) {
		return nil, fmt.Errorf("cannot verify immutable revision for %s", repo)
	}
	c.revision = info.SHA
	tree, err := c.Tree(repo)
	if err != nil {
		return nil, err
	}
	return &Snapshot{client: c, Info: info, Tree: tree}, nil
}

// Prepare is the common entry point for price and up. Reject an incompatible
// override before touching provider state or requesting a rental.
func Prepare(ctx context.Context, m catalog.Model, override string, contextLength, diskGB int) (catalog.Model, error) {
	b, err := backend.Normalize(override)
	if err != nil {
		return m, err
	}
	if b != "" && b != m.Backend {
		return m, fmt.Errorf("backend %s does not match the selected %s artifacts", b, m.Backend)
	}
	if !catalog.ValidName(m.Name) || contextLength < 0 || diskGB < 0 {
		return m, fmt.Errorf("invalid model name, context or disk size")
	}
	snap, err := PublicSnapshot(ctx, m.Repo, m.Revision)
	if err != nil {
		return m, err
	}
	return snap.Resolve(m, contextLength, diskGB)
}

func (s *Snapshot) Resolve(m catalog.Model, contextLength, diskGB int) (catalog.Model, error) {
	if !strings.EqualFold(m.Repo, s.Info.ID) || (m.Revision != "" && m.Revision != s.Info.SHA) {
		return m, fmt.Errorf("model does not match the resolved snapshot")
	}
	m.Revision = s.Info.SHA
	m.Files = nil
	m.FileBytes = 0
	var selected []TreeEntry
	switch m.Backend {
	case backend.LlamaCPP:
		tier, ok := FindTier(ListQuantTiers(s.Tree), m.Quant)
		if !ok || len(tier.Files) == 0 {
			return m, fmt.Errorf("missing or ambiguous GGUF tier %q", m.Quant)
		}
		selected = tier.Files
		m.HFFile = FirstShard(selected)
		family := shardRE.ReplaceAllString(m.HFFile, "")
		for _, file := range selected {
			if len(selected) > 1 && (!shardRE.MatchString(file.Path) || shardRE.ReplaceAllString(file.Path, "") != family) {
				return m, fmt.Errorf("multiple GGUF families for tier %s", m.Quant)
			}
		}
	case backend.VLLM:
		if m.Quant != "" || m.HFFile != "" {
			return m, fmt.Errorf("vllm requires a safetensors model")
		}
		for _, file := range s.Tree {
			if path.Dir(file.Path) == "." && strings.HasSuffix(file.Path, ".safetensors") {
				selected = append(selected, file)
			}
		}
		slices.SortFunc(selected, func(a, b TreeEntry) int { return strings.Compare(a.Path, b.Path) })
	default:
		return m, fmt.Errorf("unsupported backend %q", m.Backend)
	}
	if len(selected) == 0 {
		return m, fmt.Errorf("no selected weight files for %s", m.Repo)
	}
	for _, f := range selected {
		if f.Type != "file" || path.Clean(f.Path) != f.Path || strings.HasPrefix(f.Path, "/") || strings.HasPrefix(f.Path, "../") || strings.ContainsAny(f.Path, "?#%\\\r\n") || f.Bytes() <= 0 || f.Bytes() > math.MaxInt64-m.FileBytes {
			return m, fmt.Errorf("invalid path or missing/overflowing size for %q", f.Path)
		}
		m.Files = append(m.Files, f.Path)
		m.FileBytes += f.Bytes()
	}
	if err := RequireCompleteShards(m.Files); err != nil {
		return m, err
	}
	if m.Backend == backend.LlamaCPP {
		meta, err := s.client.ReadGGUFMeta(m.Repo, m.HFFile)
		if err != nil {
			return m, fmt.Errorf("could not read GGUF metadata for %s: %w", m.HFFile, err)
		}
		m.Architecture, m.Layers, m.KVHeads, m.HeadDim, m.MaxContext = meta.Architecture, meta.Layers, meta.KVHeads, meta.HeadDim, meta.MaxContext
	} else {
		cfg, err := s.client.Config(m.Repo)
		if err != nil {
			return m, err
		}
		if len(cfg.Architectures) != 1 {
			return m, fmt.Errorf("expected a single model architecture")
		}
		m.Architecture = cfg.Architectures[0]
		m.Layers, m.KVHeads, m.HeadDim, m.MaxContext = cfg.NumHiddenLayers, KVHeads(cfg), HeadDim(cfg), cfg.MaxPositionEmbeddings
		m.ToolParser = backend.ToolParser(m.Architecture, cfg.ModelType, "")
		if cfg.NumAttentionHeads > 0 && (m.KVHeads > cfg.NumAttentionHeads || (cfg.HeadDim == 0 && cfg.HiddenSize%cfg.NumAttentionHeads != 0)) {
			return m, fmt.Errorf("inconsistent attention head dimensions")
		}
		if s.Info.Safetensors != nil {
			var params int64
			for _, count := range s.Info.Safetensors.Parameters {
				if count < 0 || count > math.MaxInt64-params {
					return m, fmt.Errorf("invalid or overflowing parameter count")
				}
				params += count
			}
			m.DType, m.ParamCount = DominantDType(s.Info, cfg)
			if m.ParamCount < 0 {
				return m, fmt.Errorf("negative parameter count")
			}
			m.ParamCount = max(m.ParamCount, params)
			if s.Info.Safetensors.TotalFileSize < 0 || s.Info.Safetensors.TotalFileSize > m.FileBytes {
				return m, fmt.Errorf("incomplete safetensors file sizes")
			}
		}
		if err := s.checkIndex(m); err != nil {
			return m, err
		}
	}
	if m.MaxContext < 0 {
		return m, fmt.Errorf("invalid maximum context")
	}
	if !backend.Supports(m.Backend, m.Architecture) {
		return m, fmt.Errorf("unsupported %s architecture %q", m.Backend, m.Architecture)
	}
	if m.DefaultContext <= 0 {
		m.DefaultContext = config.DefaultContext
	}
	if m.MaxContext > 0 && m.DefaultContext > m.MaxContext {
		m.DefaultContext = m.MaxContext
	}
	if contextLength == 0 {
		contextLength = m.DefaultContext
	}
	if m.MaxContext > 0 && contextLength > m.MaxContext {
		return m, fmt.Errorf("requested context exceeds model maximum %d", m.MaxContext)
	}
	if err := vram.ValidateFit(m.FileBytes, m.ParamCount, m.DType, m.Layers, m.KVHeads, m.HeadDim, contextLength); err != nil {
		return m, err
	}
	if diskGB > 0 && diskGB < launch.DiskGB(m) {
		return m, fmt.Errorf("disk too small: %d GB required with image headroom", launch.DiskGB(m))
	}
	for _, f := range selected {
		if err := s.checkFile(m.Repo, f); err != nil {
			return m, fmt.Errorf("cannot verify %s: %w", f.Path, err)
		}
	}
	return m, nil
}

func (s *Snapshot) checkIndex(m catalog.Model) error {
	const index = "model.safetensors.index.json"
	indexed := slices.ContainsFunc(s.Tree, func(e TreeEntry) bool { return e.Path == index })
	if !indexed {
		if len(m.Files) != 1 || shardRE.MatchString(m.Files[0]) {
			return fmt.Errorf("missing safetensors shard index")
		}
		return nil
	}
	var data struct {
		WeightMap map[string]string `json:"weight_map"`
	}
	if err := s.client.getJSON("/"+m.Repo+"/resolve/"+m.Revision+"/"+index, &data); err != nil {
		return err
	}
	needed := map[string]bool{}
	for _, f := range data.WeightMap {
		needed[f] = true
	}
	if len(needed) != len(m.Files) {
		return fmt.Errorf("safetensors index and shard count disagree")
	}
	for _, file := range m.Files {
		if !needed[file] {
			return fmt.Errorf("unexpected safetensors artifact %s", file)
		}
	}
	return nil
}

func (s *Snapshot) checkFile(repo string, file TreeEntry) error {
	endpoint := s.client.BaseURL + "/" + repo + "/resolve/" + s.client.revision + "/" + file.Path
	req, err := http.NewRequestWithContext(s.client.ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := s.client.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if resp.Header.Get("Content-Range") != "bytes 0-0/"+strconv.FormatInt(file.Bytes(), 10) {
			return fmt.Errorf("range response does not match pinned length")
		}
	case http.StatusOK:
		if resp.ContentLength != file.Bytes() {
			return fmt.Errorf("unexpected artifact length")
		}
	default:
		return fmt.Errorf("artifact access returned HTTP %d", resp.StatusCode)
	}
	var buf [1]byte
	_, err = io.ReadFull(resp.Body, buf[:])
	return err
}
