package vast

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Client struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
}

func New(baseURL, apiKey string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		HTTPClient: &http.Client{
			Timeout: 45 * time.Second,
		},
	}
}

type Offer struct {
	ID           int64   `json:"id"`
	GPUName      string  `json:"gpu_name"`
	GPURAM       float64 `json:"gpu_ram"`
	GPUTotalRAM  float64 `json:"gpu_total_ram"`
	GPUMemBW     float64 `json:"gpu_mem_bw"`
	NumGPUs      int     `json:"num_gpus"`
	DPHTotal     float64 `json:"dph_total"`
	DLPerf       float64 `json:"dlperf"`
	Reliability  float64 `json:"reliability"`
	Reliability2 float64 `json:"reliability2"`
	Rentable     bool    `json:"rentable"`
	DiskSpace    float64 `json:"disk_space"`
	CUDAMaxGood  float64 `json:"cuda_max_good"`
	ComputeCap   int     `json:"compute_cap"`
	CPUArch      string  `json:"cpu_arch"`
	Verification string  `json:"verification"`
	InetDown     float64 `json:"inet_down"`
	MachineID    int64   `json:"machine_id"`
	HostID       int64   `json:"host_id"`
	HostingType  int     `json:"hosting_type"`
	Datacenter   bool    `json:"datacenter"`
}

func (o Offer) IsDatacenter() bool {
	return o.Datacenter || o.HostingType == 1
}

func (o Offer) VRAMMB() float64 {
	if o.GPUTotalRAM > 0 {
		return o.GPUTotalRAM
	}
	if o.NumGPUs > 1 && o.GPURAM > 0 {
		return o.GPURAM * float64(o.NumGPUs)
	}
	return o.GPURAM
}

type SearchResponse struct {
	Offers []Offer `json:"offers"`
}

type CreateResponse struct {
	Success     bool   `json:"success"`
	NewContract int64  `json:"new_contract"`
	Error       string `json:"error"`
	Msg         string `json:"msg"`
}

type Instance struct {
	ID           int64   `json:"id"`
	Label        string  `json:"label"`
	ActualStatus string  `json:"actual_status"`
	StatusMsg    string  `json:"status_msg"`
	SSHHost      string  `json:"ssh_host"`
	SSHPort      int     `json:"ssh_port"`
	DPHTotal     float64 `json:"dph_total"`
	StartDate    float64 `json:"start_date"`
	GPUName      string  `json:"gpu_name"`
	NumGPUs      int     `json:"num_gpus"`
}

type sshKeyList struct {
	Success bool `json:"success"`
	Keys    []struct {
		ID        int    `json:"id"`
		PublicKey string `json:"public_key"`
	} `json:"ssh_keys"`
}

func (c *Client) SearchOffers(f Filter) ([]Offer, error) {
	body := map[string]any{
		"type":      "ondemand",
		"rentable":  map[string]any{"eq": true},
		"rented":    map[string]any{"eq": false},
		"gpu_ram":   map[string]any{"gte": f.MinVRAMMB},
		"dph_total": map[string]any{"lte": f.MaxPrice},
		"order":     [][]string{{"dph_total", "asc"}},
	}
	if f.DiskGB > 0 {
		body["disk_space"] = map[string]any{"gte": f.DiskGB}
	}
	if f.MinComputeCap > 0 {
		body["compute_cap"] = map[string]any{"gte": f.MinComputeCap}
	}
	if f.MinCUDA > 0 {
		body["cuda_max_good"] = map[string]any{"gte": f.MinCUDA}
	}
	if f.MinMemBW > 0 {
		body["gpu_mem_bw"] = map[string]any{"gte": f.MinMemBW}
	}
	if f.MinReliability > 0 {
		body["reliability"] = map[string]any{"gte": f.MinReliability}
	}
	if f.MinInetDownMbps > 0 {
		body["inet_down"] = map[string]any{"gte": f.MinInetDownMbps}
	}
	if f.RequireVerified {
		body["verified"] = map[string]any{"eq": true}
	}
	if f.CPUArch != "" {
		body["cpu_arch"] = map[string]any{"eq": f.CPUArch}
	}
	var resp SearchResponse
	if err := c.doJSON(http.MethodPost, "/api/v0/bundles/", body, &resp); err != nil {
		return nil, err
	}
	return resp.Offers, nil
}

type CreateRequest struct {
	Image         string            `json:"image"`
	Label         string            `json:"label"`
	Disk          int               `json:"disk"`
	Runtype       string            `json:"runtype"`
	Onstart       string            `json:"onstart"`
	Env           map[string]string `json:"env"`
	CancelUnavail bool              `json:"cancel_unavail"`
}

func (c *Client) CreateInstance(offerID int64, req CreateRequest) (int64, error) {
	var resp CreateResponse
	if err := c.doJSON(http.MethodPut, fmt.Sprintf("/api/v0/asks/%d/", offerID), req, &resp); err != nil {
		return 0, err
	}
	if !resp.Success {
		msg := resp.Msg
		if msg == "" {
			msg = resp.Error
		}
		if msg == "" {
			msg = "create rejected"
		}
		return 0, fmt.Errorf("vast create rejected: %s", msg)
	}
	if resp.NewContract == 0 {
		msg := resp.Msg
		if msg == "" {
			msg = resp.Error
		}
		if msg == "" {
			msg = "create instance returned no id"
		}
		return 0, &AmbiguousCreateError{Msg: msg}
	}
	return resp.NewContract, nil
}

// AmbiguousCreateError means the provider accepted create without a contract ID.
// The rental may already exist and must be reconciled by label.
type AmbiguousCreateError struct {
	Msg string
}

func (e *AmbiguousCreateError) Error() string {
	if e == nil || e.Msg == "" {
		return "vast create returned no id"
	}
	return "vast create returned no id: " + e.Msg
}

func IsAmbiguousCreate(err error) bool {
	var amb *AmbiguousCreateError
	return errors.As(err, &amb)
}

func (c *Client) GetInstance(id int64) (*Instance, error) {
	raw, err := c.do(http.MethodGet, fmt.Sprintf("/api/v0/instances/%d/", id), nil)
	if err != nil {
		return nil, err
	}
	var wrap struct {
		Instances json.RawMessage `json:"instances"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return nil, err
	}
	if len(wrap.Instances) == 0 || string(wrap.Instances) == "null" {
		return nil, fmt.Errorf("instance %d not found", id)
	}
	var inst Instance
	if wrap.Instances[0] == '[' {
		var arr []Instance
		if err := json.Unmarshal(wrap.Instances, &arr); err != nil {
			return nil, err
		}
		if len(arr) == 0 {
			return nil, fmt.Errorf("instance %d not found", id)
		}
		inst = arr[0]
	} else {
		if err := json.Unmarshal(wrap.Instances, &inst); err != nil {
			return nil, err
		}
	}
	if inst.ID == 0 {
		inst.ID = id
	}
	return &inst, nil
}

func (c *Client) ListInstances() ([]Instance, error) {
	raw, err := c.do(http.MethodGet, "/api/v0/instances/", nil)
	if err != nil {
		return nil, err
	}
	var wrap struct {
		Success   *bool       `json:"success"`
		Instances *[]Instance `json:"instances"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return nil, fmt.Errorf("vast instances: malformed response")
	}
	if wrap.Success != nil && !*wrap.Success {
		return nil, fmt.Errorf("vast instances: unsuccessful response")
	}
	if wrap.Instances == nil {
		return nil, fmt.Errorf("vast instances: missing instances list")
	}
	seen := map[int64]string{}
	for _, inst := range *wrap.Instances {
		if prev, ok := seen[inst.ID]; ok && prev != inst.ActualStatus {
			return nil, fmt.Errorf("vast instances: conflicting rows for %d", inst.ID)
		}
		seen[inst.ID] = inst.ActualStatus
	}
	return *wrap.Instances, nil
}

func (c *Client) DestroyInstance(id int64) error {
	raw, err := c.do(http.MethodDelete, fmt.Sprintf("/api/v0/instances/%d/", id), nil)
	if err != nil {
		return err
	}
	var resp struct {
		Success *bool  `json:"success"`
		Error   string `json:"error"`
		Msg     string `json:"msg"`
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("vast destroy: malformed response")
	}
	if resp.Error == "not_found" {
		return nil
	}
	if resp.Success != nil && !*resp.Success {
		msg := resp.Msg
		if msg == "" {
			msg = resp.Error
		}
		if msg == "" {
			msg = "destroy rejected"
		}
		return fmt.Errorf("vast destroy failed: %s", msg)
	}
	return nil
}

func IsGone(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) && httpErr.Status == http.StatusNotFound {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "http 404") || strings.Contains(s, "not found") || strings.Contains(s, "not_found")
}

// HTTPError is a Vast API failure. The message includes status and response
// text, never the API key.
type HTTPError struct {
	Status int
	Msg    string
}

func (e *HTTPError) Error() string {
	if e == nil {
		return "vast.ai HTTP error"
	}
	if e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden {
		if e.Msg != "" {
			return fmt.Sprintf("vast.ai authentication failed: HTTP %d: %s", e.Status, e.Msg)
		}
		return "vast.ai authentication failed"
	}
	if e.Msg != "" {
		return fmt.Sprintf("vast.ai HTTP %d: %s", e.Status, e.Msg)
	}
	return fmt.Sprintf("vast.ai HTTP %d", e.Status)
}

func IsAuthError(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.Status == http.StatusUnauthorized || httpErr.Status == http.StatusForbidden
	}
	return strings.Contains(strings.ToLower(err.Error()), "authentication failed")
}

// IsCreateRetryable reports a definitive offer-specific refusal. Ambiguous
// creates, timeouts, rate limits, and auth errors are not retryable.
func IsCreateRetryable(err error) bool {
	if err == nil || IsAuthError(err) || IsAmbiguousCreate(err) {
		return false
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.Status {
		case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusGone:
			return true
		}
	}
	return false
}

func redactSecret(s, secret string) string {
	if secret == "" || s == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "[redacted]")
}

func vastResponseMsg(raw []byte) string {
	var wrap struct {
		Msg    string `json:"msg"`
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	if json.Unmarshal(raw, &wrap) == nil {
		switch {
		case strings.TrimSpace(wrap.Msg) != "":
			return strings.TrimSpace(wrap.Msg)
		case strings.TrimSpace(wrap.Error) != "":
			return strings.TrimSpace(wrap.Error)
		case strings.TrimSpace(wrap.Detail) != "":
			return strings.TrimSpace(wrap.Detail)
		}
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

func (c *Client) FetchLogs(id int64) (string, error) {
	var resp struct {
		Success   bool   `json:"success"`
		ResultURL string `json:"result_url"`
		Msg       string `json:"msg"`
	}
	if err := c.doJSON(http.MethodPut, fmt.Sprintf("/api/v0/instances/request_logs/%d/", id), map[string]string{"tail": "200"}, &resp); err != nil {
		return "", err
	}
	if resp.ResultURL == "" {
		return "", fmt.Errorf("vast logs: empty result url")
	}
	var last error
	for i := 0; i < 8; i++ {
		req, err := http.NewRequest(http.MethodGet, resp.ResultURL, nil)
		if err != nil {
			return "", err
		}
		httpResp, err := c.HTTPClient.Do(req)
		if err != nil {
			last = err
			time.Sleep(300 * time.Millisecond)
			continue
		}
		body, err := io.ReadAll(io.LimitReader(httpResp.Body, 2<<20))
		_ = httpResp.Body.Close()
		if err != nil {
			last = err
			time.Sleep(300 * time.Millisecond)
			continue
		}
		if httpResp.StatusCode == 200 {
			return string(body), nil
		}
		last = fmt.Errorf("vast logs HTTP %d", httpResp.StatusCode)
		time.Sleep(300 * time.Millisecond)
	}
	if last == nil {
		last = fmt.Errorf("vast logs timeout")
	}
	return "", last
}

func (c *Client) ListSSHKeys() ([]string, error) {
	raw, err := c.do(http.MethodGet, "/api/v0/ssh/", nil)
	if err != nil {
		return nil, err
	}
	var keys []string
	var arr []map[string]any
	if json.Unmarshal(raw, &arr) == nil {
		for _, m := range arr {
			if s, ok := m["public_key"].(string); ok {
				keys = append(keys, s)
			}
		}
		return keys, nil
	}
	var wrap sshKeyList
	if err := json.Unmarshal(raw, &wrap); err == nil {
		for _, k := range wrap.Keys {
			keys = append(keys, k.PublicKey)
		}
	}
	return keys, nil
}

func (c *Client) CreateSSHKey(pub string) error {
	return c.doJSON(http.MethodPost, "/api/v0/ssh/", map[string]string{"ssh_key": pub}, nil)
}

func (c *Client) doJSON(method, path string, payload any, dest any) error {
	raw, err := c.do(method, path, payload)
	if err != nil {
		return err
	}
	if dest == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		return fmt.Errorf("decode vast response: %w", err)
	}
	return nil
}

func (c *Client) do(method, path string, payload any) ([]byte, error) {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := redactSecret(vastResponseMsg(raw), c.APIKey)
		return nil, &HTTPError{Status: resp.StatusCode, Msg: msg}
	}
	return raw, nil
}

func LabelFor(id string) string {
	return "vastly-" + id
}

func IsVastlyLabel(label string) bool {
	return strings.HasPrefix(label, "vastly-")
}
