package vast

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	ctx        context.Context
	secrets    []string
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
}

// WithContext returns an independent view. Cleanup always uses a fresh budget.
func (c *Client) WithContext(ctx context.Context, secrets ...string) *Client {
	copy := *c
	copy.ctx = ctx
	copy.secrets = append(append([]string{}, c.secrets...), secrets...)
	return &copy
}

func (c *Client) context() context.Context {
	if c.ctx != nil {
		return c.ctx
	}
	return context.Background()
}

func (c *Client) redact(msg string) string {
	for _, key := range append([]string{c.APIKey, os.Getenv("HF_TOKEN"), os.Getenv("HUGGING_FACE_HUB_TOKEN"), os.Getenv("OPENAI_API_KEY")}, c.secrets...) {
		msg = redactSecret(msg, key)
	}
	return msg
}

func New(baseURL, apiKey string) *Client {
	// HTTP/2 keeps reusing a dead connection after a timeout, for example after
	// a network switch. HTTP/1.1 closes it, so the next request connects again.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = nil // the clone would still offer HTTP/2 to the server
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		HTTPClient: &http.Client{
			Transport:     transport,
			Timeout:       45 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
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

	InetDownCost *Rate `json:"inet_down_cost"` // $/GB set by the host, nil if not reported

	MachineID   int64 `json:"machine_id"`
	HostID      int64 `json:"host_id"`
	HostingType int   `json:"hosting_type"`
	Datacenter  bool  `json:"datacenter"`
}

// Rate is a price that is only displayed. A malformed one becomes NaN, so that
// it reads as unknown without failing the whole search.
type Rate float64

func (r *Rate) UnmarshalJSON(b []byte) error {
	var v float64
	if json.Unmarshal(b, &v) != nil {
		v = math.NaN()
	}
	*r = Rate(v)
	return nil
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
		body["allocated_storage"] = f.DiskGB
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
	if f.MaxPrice <= 0 || math.IsNaN(f.MaxPrice) || math.IsInf(f.MaxPrice, 0) {
		return nil, fmt.Errorf("max price must be finite and positive")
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
	if !resp.Success || resp.Error != "" {
		if resp.NewContract > 0 {
			return 0, &AmbiguousCreateError{ReportedID: resp.NewContract, Msg: "conflicting contract ID on rejected create"}
		}
		msg := resp.Msg
		if msg == "" {
			msg = resp.Error
		}
		if msg == "" {
			msg = "create rejected"
		}
		return 0, fmt.Errorf("vast create rejected: %s", c.redact(msg))
	}
	if resp.NewContract <= 0 {
		msg := resp.Msg
		if msg == "" {
			msg = resp.Error
		}
		if msg == "" {
			msg = "create instance returned no id"
		}
		return 0, &AmbiguousCreateError{Msg: c.redact(msg)}
	}
	return resp.NewContract, nil
}

// AmbiguousCreateError means the provider accepted create without a contract ID.
// The rental may already exist and must be reconciled by label.
type AmbiguousCreateError struct {
	ReportedID int64
	Msg        string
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

// Invalid inventory is never evidence of absence. A missing ID must not
// silently turn a live contract into a different (zero) contract.
var ErrInventory = errors.New("invalid instance inventory")

// ErrIdentity is a reply about a different instance than the requested one.
var ErrIdentity = fmt.Errorf("%w: wrong instance", ErrInventory)

// ErrNoInstance is a successful detail reply without an instance. Vast sends
// it for destroyed and unknown IDs alike, so it needs corroboration.
var ErrNoInstance = fmt.Errorf("%w: no instance with this ID", ErrInventory)

func decodeInstances(raw []byte, detail bool) ([]Instance, error) {
	var wrap struct {
		Success   json.RawMessage `json:"success"`
		Error     json.RawMessage `json:"error"`
		Instances json.RawMessage `json:"instances"`
	}
	if json.Unmarshal(raw, &wrap) != nil || len(wrap.Instances) == 0 || (len(wrap.Success) > 0 && string(wrap.Success) != "true") || (len(wrap.Error) > 0 && string(wrap.Error) != "null" && string(wrap.Error) != `""`) {
		return nil, fmt.Errorf("%w: incomplete or failed response", ErrInventory)
	}
	data := wrap.Instances
	if detail && string(data) == "null" {
		return nil, ErrNoInstance
	}
	if detail && data[0] == '{' {
		data = append(append([]byte{'['}, data...), ']')
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, ErrInventory
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, ErrInventory
	}
	for key, val := range fields {
		switch key {
		case "partial", "has_more", "truncated", "incomplete":
			if string(val) != "false" {
				return nil, ErrInventory
			}
		case "complete", "is_complete":
			if string(val) != "true" {
				return nil, ErrInventory
			}
		case "next", "next_page", "next_cursor", "pagination", "continuation_token":
			if string(val) != "null" && string(val) != `""` {
				return nil, ErrInventory
			}
		case "total", "total_count":
			var count int
			if json.Unmarshal(val, &count) != nil || count != len(rows) {
				return nil, ErrInventory
			}
		}
	}
	var list []Instance
	if json.Unmarshal(data, &list) != nil || list == nil || (detail && len(list) != 1) {
		return nil, fmt.Errorf("%w: missing or ambiguous list", ErrInventory)
	}
	seen := make(map[int64]bool, len(list))
	for index := range list {
		if string(rows[index]["actual_status"]) == "null" {
			list[index].ActualStatus = "provisioning"
		}
		inst := list[index]
		if inst.ID <= 0 || seen[inst.ID] || strings.TrimSpace(inst.ActualStatus) == "" {
			return nil, fmt.Errorf("%w: missing status, invalid or duplicate id %d", ErrInventory, inst.ID)
		}
		seen[inst.ID] = true
	}
	return list, nil
}

func (c *Client) GetInstance(id int64) (*Instance, error) {
	raw, err := c.do(http.MethodGet, fmt.Sprintf("/api/v0/instances/%d/", id), nil)
	if err != nil {
		return nil, err
	}
	list, err := decodeInstances(raw, true)
	if err != nil {
		return nil, err
	}
	if list[0].ID != id {
		return nil, fmt.Errorf("%w: requested %d but received %d", ErrIdentity, id, list[0].ID)
	}
	return &list[0], nil
}

// ListInstances returns the whole v1 inventory or an error. A short, changing
// or inconsistent listing is an error, because absence from it proves nothing.
func (c *Client) ListInstances() ([]Instance, error) {
	const path = "/api/v1/instances/"
	list := []Instance{}
	ids := map[int64]bool{}
	cursors := map[string]bool{}
	total, query := -1, ""
	for {
		raw, err := c.do(http.MethodGet, path+query, nil)
		if err != nil {
			return nil, err
		}
		rows, pageTotal, next, err := decodePage(raw)
		if err != nil {
			return nil, err
		}
		if total >= 0 && pageTotal != total {
			return nil, fmt.Errorf("%w: total changed from %d to %d between pages", ErrInventory, total, pageTotal)
		}
		total = pageTotal
		for _, inst := range rows {
			if ids[inst.ID] {
				return nil, fmt.Errorf("%w: id %d on more than one page", ErrInventory, inst.ID)
			}
			ids[inst.ID] = true
		}
		list = append(list, rows...)
		if next == "" {
			if len(list) != total {
				return nil, fmt.Errorf("%w: received %d of %d instances", ErrInventory, len(list), total)
			}
			return list, nil
		}
		if len(rows) == 0 || len(list) >= total || cursors[next] {
			return nil, fmt.Errorf("%w: pagination does not advance", ErrInventory)
		}
		cursors[next] = true
		query = "?after_token=" + url.QueryEscape(next)
	}
}

// decodePage requires every v1 envelope field. An empty cursor is the last page.
func decodePage(raw []byte) (rows []Instance, total int, next string, err error) {
	rows, err = decodeInstances(raw, false)
	if err != nil {
		return nil, 0, "", err
	}
	var page struct {
		Success *bool           `json:"success"`
		Found   *int            `json:"instances_found"` // on this page
		Total   *int            `json:"total_instances"` // on all pages
		Next    json.RawMessage `json:"next_token"`
	}
	if json.Unmarshal(raw, &page) != nil || page.Success == nil || page.Found == nil || page.Total == nil || len(page.Next) == 0 {
		return nil, 0, "", fmt.Errorf("%w: incomplete page", ErrInventory)
	}
	if *page.Found != len(rows) {
		return nil, 0, "", fmt.Errorf("%w: page reports %d instances but has %d", ErrInventory, *page.Found, len(rows))
	}
	if string(page.Next) != "null" && (json.Unmarshal(page.Next, &next) != nil || next == "") {
		return nil, 0, "", fmt.Errorf("%w: invalid page cursor", ErrInventory)
	}
	return rows, *page.Total, next, nil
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
	if resp.Success == nil || !*resp.Success || resp.Error != "" {
		msg := resp.Msg
		if msg == "" {
			msg = resp.Error
		}
		if msg == "" {
			msg = "destroy rejected"
		}
		return fmt.Errorf("vast destroy failed: %s", c.redact(msg))
	}
	return nil
}

// IsGone reports a 404 to a DELETE. Vast also answers an invalid key with 404.
func IsGone(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) && httpErr.Status == http.StatusNotFound {
		return !httpErr.auth()
	}
	return err.Error() == "vast.ai HTTP 404"
}

// HTTPError is a Vast API failure. The message includes status and response
// text, never the API key.
type HTTPError struct {
	Code   string // Provider error code. A create reply must also be well formed.
	Status int
	Msg    string

	RetryAfter time.Duration
}

// Vast answers a missing key with 403 and an invalid one with 404.
func (e *HTTPError) auth() bool {
	return e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden || (e.Status == http.StatusNotFound && e.Code == "auth_error")
}

func (e *HTTPError) Error() string {
	if e == nil {
		return "vast.ai HTTP error"
	}
	if e.auth() {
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
		return httpErr.auth()
	}
	return false
}

// A rate limit refuses this request but must never trigger an immediate retry.
// Contradictory success evidence is classified as ambiguous by do. Other
// refusals need a documented status and a provider error code.
func IsCreateRefused(err error) bool {
	if IsAuthError(err) || IsCreateRetryable(err) {
		return true
	}
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		return false
	}
	switch httpErr.Status {
	case http.StatusTooManyRequests:
		return true
	case http.StatusBadRequest, http.StatusNotFound, http.StatusGone:
		return httpErr.Code != ""
	}
	return false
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
		case http.StatusNotFound, http.StatusGone:
			// The documented 404 has code invalid_args and names no_such_ask only in msg.
			return httpErr.Code == "no_such_ask" || (httpErr.Code != "" && strings.Contains(httpErr.Msg, "no_such_ask"))
		case http.StatusBadRequest:
			msg := strings.ToLower(httpErr.Msg)
			return strings.Contains(msg, "offer") && (strings.Contains(msg, "unavailable") || strings.Contains(msg, "no longer available") || strings.Contains(msg, "already rented") || strings.Contains(msg, "not found"))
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
	return "unexpected provider response"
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
	for i := 0; i < 2; i++ {
		req, err := http.NewRequestWithContext(c.context(), http.MethodGet, resp.ResultURL, nil)
		if err != nil {
			return "", err
		}
		httpResp, err := c.HTTPClient.Do(req)
		if err != nil {
			last = err
			select {
			case <-c.context().Done():
				return "", c.context().Err()
			case <-time.After(300 * time.Millisecond):
			}
			continue
		}
		body, err := io.ReadAll(io.LimitReader(httpResp.Body, 2<<20))
		_ = httpResp.Body.Close()
		if err != nil {
			last = err
			select {
			case <-c.context().Done():
				return "", c.context().Err()
			case <-time.After(300 * time.Millisecond):
			}
			continue
		}
		if httpResp.StatusCode == 200 {
			return string(body), nil
		}
		last = fmt.Errorf("vast logs HTTP %d", httpResp.StatusCode)
		select {
		case <-c.context().Done():
			return "", c.context().Err()
		case <-time.After(300 * time.Millisecond):
		}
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
	req, err := http.NewRequestWithContext(c.context(), method, c.BaseURL+path, body)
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
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > 8<<20 {
		return nil, fmt.Errorf("oversized provider response")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || (method == http.MethodGet && resp.StatusCode != http.StatusOK) {
		msg := c.redact(vastResponseMsg(raw))
		if strings.HasPrefix(path, "/api/v0/asks/") {
			var reply CreateResponse
			if json.Unmarshal(raw, &reply) != nil {
				// No code: an unreadable reply never proves a refusal.
				return nil, &HTTPError{Status: resp.StatusCode, Msg: msg}
			}
			if reply.NewContract != 0 || reply.Success {
				return nil, &AmbiguousCreateError{ReportedID: reply.NewContract, Msg: "inconsistent create response"}
			}
		}
		var info struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &info)
		return nil, &HTTPError{Status: resp.StatusCode, Msg: msg, Code: info.Error, RetryAfter: retryAfter(resp.Header.Get("Retry-After"))}
	}
	return raw, nil
}

// retryAfter accepts both standard forms, seconds or a date.
func retryAfter(value string) time.Duration {
	if seconds, err := strconv.ParseInt(value, 10, 32); err == nil {
		return max(0, time.Duration(seconds)*time.Second)
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(at))
	}
	return 0
}

func LabelFor(id string) string {
	return "vastly-" + id
}

func IsVastlyLabel(label string) bool {
	return strings.HasPrefix(label, "vastly-") && len(label) > len("vastly-") && !strings.ContainsAny(label, " \t\r\n")
}
