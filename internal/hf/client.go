package hf

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type Client struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

func New(baseURL, token string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   token,
		HTTPClient: &http.Client{
			Timeout: 60 * time.Second,
		},
	}
}

type ModelInfo struct {
	ID          string           `json:"id"`
	Gated       any              `json:"gated"`
	Private     bool             `json:"private"`
	LibraryName string           `json:"library_name"`
	Tags        []string         `json:"tags"`
	PipelineTag string           `json:"pipeline_tag"`
	Siblings    []Sibling        `json:"siblings"`
	Safetensors *SafetensorsInfo `json:"safetensors"`
	GGUF        *GGUFInfo        `json:"gguf"`
	Config      map[string]any   `json:"config"`
}

type Sibling struct {
	RFilename string `json:"rfilename"`
}

type SafetensorsInfo struct {
	Parameters    map[string]int64 `json:"parameters"`
	Total         int64            `json:"total"`
	TotalFileSize int64            `json:"totalFileSize"`
}

type GGUFInfo struct {
	Total         int64  `json:"total"`
	Architecture  string `json:"architecture"`
	TotalFileSize int64  `json:"totalFileSize"`
}

type TreeEntry struct {
	Type string `json:"type"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	LFS  *struct {
		Size int64 `json:"size"`
	} `json:"lfs"`
}

func (e TreeEntry) Bytes() int64 {
	if e.LFS != nil && e.LFS.Size > 0 {
		return e.LFS.Size
	}
	return e.Size
}

type ConfigJSON struct {
	Architectures         []string `json:"architectures"`
	ModelType             string   `json:"model_type"`
	HiddenSize            int      `json:"hidden_size"`
	NumHiddenLayers       int      `json:"num_hidden_layers"`
	NumAttentionHeads     int      `json:"num_attention_heads"`
	NumKeyValueHeads      int      `json:"num_key_value_heads"`
	HeadDim               int      `json:"head_dim"`
	MaxPositionEmbeddings int      `json:"max_position_embeddings"`
	TorchDtype            string   `json:"torch_dtype"`
}

func ParseRepo(input string) (string, error) {
	s := strings.TrimSpace(input)
	s = strings.TrimSuffix(s, "/")
	if s == "" {
		return "", fmt.Errorf("empty model id")
	}
	if strings.Contains(s, "huggingface.co/") {
		u, err := url.Parse(s)
		if err != nil {
			return "", fmt.Errorf("invalid huggingface url")
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) >= 2 && parts[0] != "models" {
			return parts[0] + "/" + parts[1], nil
		}
		if len(parts) >= 3 && parts[0] == "models" {
			return parts[1] + "/" + parts[2], nil
		}
		return "", fmt.Errorf("could not parse huggingface url")
	}
	if strings.Count(s, "/") != 1 {
		return "", fmt.Errorf("expected huggingface id org/name or a huggingface.co URL")
	}
	return s, nil
}

func (c *Client) Model(repo string) (*ModelInfo, error) {
	var info ModelInfo
	if err := c.getJSON("/api/models/"+repo, &info); err != nil {
		return nil, err
	}
	if info.ID == "" {
		info.ID = repo
	}
	return &info, nil
}

func (c *Client) Tree(repo string) ([]TreeEntry, error) {
	next := c.BaseURL + "/api/models/" + repo + "/tree/main?recursive=true"
	var all []TreeEntry
	for next != "" {
		body, link, err := c.getURL(next)
		if err != nil {
			return nil, err
		}
		var page []TreeEntry
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("decode huggingface response: %w", err)
		}
		all = append(all, page...)
		next = nextLink(link, c.BaseURL)
	}
	return all, nil
}

func IsGated(info *ModelInfo) bool {
	if info == nil || info.Gated == nil {
		return false
	}
	switch v := info.Gated.(type) {
	case bool:
		return v
	case string:
		s := strings.ToLower(strings.TrimSpace(v))
		return s != "" && s != "false"
	default:
		return false
	}
}

func RequireAccess(repo, token string) error {
	info, err := New(configHFBase(), token).Model(repo)
	if err != nil {
		return err
	}
	if IsGated(info) && strings.TrimSpace(token) == "" {
		return fmt.Errorf("%s is gated; set HF_TOKEN before pricing or renting", repo)
	}
	return nil
}

func VerifyArtifacts(repo string, files []string, token string) error {
	if len(files) == 0 {
		return fmt.Errorf("no selected artifacts for %s", repo)
	}
	c := New(configHFBase(), token)
	for _, file := range files {
		path := "/" + repo + "/resolve/main/" + file
		buf, err := c.GetRange(path, 0, 0)
		if err != nil {
			return fmt.Errorf("cannot verify %s: %w", file, err)
		}
		if len(buf) == 0 {
			return fmt.Errorf("truncated metadata for %s", file)
		}
	}
	return nil
}

func configHFBase() string {
	if u := strings.TrimSpace(os.Getenv("VASTLY_HF_URL")); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "https://huggingface.co"
}

func (c *Client) Config(repo string) (*ConfigJSON, error) {
	var cfg ConfigJSON
	if err := c.getJSON("/"+repo+"/raw/main/config.json", &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Client) getJSON(path string, dest any) error {
	body, err := c.get(path, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, dest); err != nil {
		return fmt.Errorf("decode huggingface response: %w", err)
	}
	return nil
}

func (c *Client) GetRange(path string, start, end int64) ([]byte, error) {
	h := http.Header{}
	h.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	return c.get(path, h)
}

func (c *Client) get(path string, extra http.Header) ([]byte, error) {
	body, _, err := c.getURLExtra(c.BaseURL+path, extra)
	return body, err
}

func (c *Client) getURL(rawURL string) ([]byte, string, error) {
	return c.getURLExtra(rawURL, nil)
}

func (c *Client) getURLExtra(rawURL string, extra http.Header) ([]byte, string, error) {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	for k, vs := range extra {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, "", fmt.Errorf("huggingface denied access to %s (gated or private models need HF_TOKEN)", rawURL)
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, "", fmt.Errorf("huggingface path not found: %s", rawURL)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("huggingface HTTP %d for %s", resp.StatusCode, rawURL)
	}
	return body, resp.Header.Get("Link"), nil
}

func nextLink(link, base string) string {
	for _, part := range strings.Split(link, ",") {
		part = strings.TrimSpace(part)
		if !strings.Contains(part, `rel="next"`) && !strings.Contains(part, "rel=next") {
			continue
		}
		start := strings.Index(part, "<")
		end := strings.Index(part, ">")
		if start < 0 || end <= start {
			continue
		}
		raw := part[start+1 : end]
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		baseURL, err := url.Parse(base)
		if err != nil || u.Host != baseURL.Host {
			return ""
		}
		return raw
	}
	return ""
}

func HasGGUF(info *ModelInfo, tree []TreeEntry) bool {
	if info != nil && (strings.EqualFold(info.LibraryName, "gguf") || containsTag(info.Tags, "gguf")) {
		return true
	}
	for _, s := range infoSiblings(info) {
		if strings.HasSuffix(strings.ToLower(s), ".gguf") {
			return true
		}
	}
	for _, e := range tree {
		if strings.HasSuffix(strings.ToLower(e.Path), ".gguf") {
			return true
		}
	}
	return false
}

func HasSafetensors(info *ModelInfo, tree []TreeEntry) bool {
	if info != nil && info.Safetensors != nil && info.Safetensors.Total > 0 {
		return true
	}
	for _, s := range infoSiblings(info) {
		if strings.HasSuffix(strings.ToLower(s), ".safetensors") {
			return true
		}
	}
	for _, e := range tree {
		if strings.HasSuffix(strings.ToLower(e.Path), ".safetensors") {
			return true
		}
	}
	return false
}

func infoSiblings(info *ModelInfo) []string {
	if info == nil {
		return nil
	}
	out := make([]string, 0, len(info.Siblings))
	for _, s := range info.Siblings {
		out = append(out, s.RFilename)
	}
	return out
}

func containsTag(tags []string, want string) bool {
	for _, t := range tags {
		if strings.EqualFold(t, want) {
			return true
		}
	}
	return false
}

func DominantDType(info *ModelInfo, cfg *ConfigJSON) (string, int64) {
	if info != nil && info.Safetensors != nil {
		var best string
		var bestN int64
		for dt, n := range info.Safetensors.Parameters {
			if n > bestN {
				bestN = n
				best = dt
			}
		}
		total := info.Safetensors.Total
		if total == 0 {
			total = bestN
		}
		if best != "" {
			return best, total
		}
		if total > 0 {
			return "BF16", total
		}
	}
	if cfg != nil && cfg.TorchDtype != "" {
		return strings.ToUpper(cfg.TorchDtype), 0
	}
	return "BF16", 0
}

func HeadDim(cfg *ConfigJSON) int {
	if cfg == nil {
		return 0
	}
	if cfg.HeadDim > 0 {
		return cfg.HeadDim
	}
	if cfg.NumAttentionHeads > 0 && cfg.HiddenSize > 0 {
		return cfg.HiddenSize / cfg.NumAttentionHeads
	}
	return 0
}

func KVHeads(cfg *ConfigJSON) int {
	if cfg == nil {
		return 0
	}
	if cfg.NumKeyValueHeads > 0 {
		return cfg.NumKeyValueHeads
	}
	return cfg.NumAttentionHeads
}
