package vast

import (
	"bytes"
	"encoding/json"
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
	NumGPUs      int     `json:"num_gpus"`
	DPHTotal     float64 `json:"dph_total"`
	DLPerf       float64 `json:"dlperf"`
	Reliability  float64 `json:"reliability"`
	Reliability2 float64 `json:"reliability2"`
	Rentable     bool    `json:"rentable"`
	DiskSpace    float64 `json:"disk_space"`
	CUDAMaxGood  float64 `json:"cuda_max_good"`
	DirectPorts  int     `json:"direct_port_count"`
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
	PublicIP     string  `json:"public_ipaddr"`
	DPHTotal     float64 `json:"dph_total"`
	StartDate    float64 `json:"start_date"`
	GPUName      string  `json:"gpu_name"`
	NumGPUs      int     `json:"num_gpus"`
	Ports        any     `json:"ports"`
}

type sshKeyList struct {
	Success bool `json:"success"`
	Keys    []struct {
		ID        int    `json:"id"`
		PublicKey string `json:"public_key"`
	} `json:"ssh_keys"`
}

func (c *Client) SearchOffers(minVRAMMB int, maxPrice float64, diskGB int, needDirectPort bool) ([]Offer, error) {
	body := map[string]any{
		"limit":     64,
		"type":      "ondemand",
		"rentable":  map[string]any{"eq": true},
		"rented":    map[string]any{"eq": false},
		"gpu_ram":   map[string]any{"gte": minVRAMMB},
		"dph_total": map[string]any{"lte": maxPrice},
		"order":     [][]string{{"dph_total", "asc"}},
	}
	if diskGB > 0 {
		body["disk_space"] = map[string]any{"gte": diskGB}
	}
	if needDirectPort {
		body["direct_port_count"] = map[string]any{"gte": 1}
	}
	var resp SearchResponse
	if err := c.doJSON(http.MethodPost, "/api/v0/bundles/", body, &resp); err != nil {
		return nil, err
	}
	return resp.Offers, nil
}

func FilterOffers(offers []Offer, minVRAMMB int, maxPrice float64, diskGB int) []Offer {
	out := make([]Offer, 0, len(offers))
	for _, o := range offers {
		if o.VRAMMB() > 0 && o.VRAMMB() < float64(minVRAMMB) {
			continue
		}
		if o.DPHTotal <= 0 || o.DPHTotal > maxPrice {
			continue
		}
		if diskGB > 0 && o.DiskSpace > 0 && o.DiskSpace < float64(diskGB) {
			continue
		}
		out = append(out, o)
	}
	return out
}

type PriceRange struct {
	Count         int
	Cheapest      float64
	Typical       float64
	Fastest       float64
	CheapestOffer Offer
}

func SummarizePrices(offers []Offer) PriceRange {
	if len(offers) == 0 {
		return PriceRange{}
	}
	prices := make([]float64, len(offers))
	cheapest := offers[0]
	fastest := offers[0]
	for i, o := range offers {
		prices[i] = o.DPHTotal
		if o.DPHTotal < cheapest.DPHTotal {
			cheapest = o
		}
		if o.DLPerf > fastest.DLPerf || (o.DLPerf == fastest.DLPerf && o.DPHTotal < fastest.DPHTotal) {
			fastest = o
		}
	}
	sortFloats(prices)
	typical := prices[len(prices)/2]
	return PriceRange{
		Count:         len(offers),
		Cheapest:      cheapest.DPHTotal,
		Typical:       typical,
		Fastest:       fastest.DPHTotal,
		CheapestOffer: cheapest,
	}
}

func sortFloats(a []float64) {
	for i := 0; i < len(a); i++ {
		for j := i + 1; j < len(a); j++ {
			if a[j] < a[i] {
				a[i], a[j] = a[j], a[i]
			}
		}
	}
}

func Cheapest(offers []Offer) (Offer, bool) {
	if len(offers) == 0 {
		return Offer{}, false
	}
	best := offers[0]
	for _, o := range offers[1:] {
		if o.DPHTotal < best.DPHTotal {
			best = o
		}
	}
	return best, true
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
	if resp.NewContract == 0 {
		msg := resp.Msg
		if msg == "" {
			msg = resp.Error
		}
		if msg == "" {
			msg = "create instance returned no id"
		}
		return 0, fmt.Errorf("vast create failed: %s", msg)
	}
	return resp.NewContract, nil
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
		Instances []Instance `json:"instances"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return nil, err
	}
	return wrap.Instances, nil
}

func (c *Client) DestroyInstance(id int64) error {
	raw, err := c.do(http.MethodDelete, fmt.Sprintf("/api/v0/instances/%d/", id), nil)
	if err != nil {
		return err
	}
	var resp struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
		Msg     string `json:"msg"`
	}
	_ = json.Unmarshal(raw, &resp)
	if resp.Error == "not_found" {
		return nil
	}
	return nil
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
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("vast.ai authentication failed")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("vast.ai HTTP %d", resp.StatusCode)
	}
	return raw, nil
}

func LabelFor(id string) string {
	return "vastly-" + id
}

func IsVastlyLabel(label string) bool {
	return strings.HasPrefix(label, "vastly-")
}
