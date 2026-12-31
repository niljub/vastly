package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vasttest"
)

func TestModelTransferEstimate(t *testing.T) {
	const qwen7B = 15_231_271_864 // the shards of the shipped vLLM model
	rate := func(v vast.Rate) *vast.Rate { return &v }
	for _, tc := range []struct {
		name  string
		rate  *vast.Rate
		bytes int64
		want  string
	}{
		{"live test host", rate(0.039), qwen7B, "model download ~$0.59 at $0.039/GB"},
		{"cheap host", rate(0.005), qwen7B, "model download ~$0.08 at $0.005/GB"},
		{"free transfer", rate(0), qwen7B, "model download ~$0.00 at $0/GB"},
		{"below a cent", rate(0.0001), qwen7B, "model download <$0.01 at $0.0001/GB"},
		{"no price", nil, qwen7B, "model download cost unknown"},
		{"negative price", rate(-1), qwen7B, "model download cost unknown"},
		{"invalid price", rate(vast.Rate(math.NaN())), qwen7B, "model download cost unknown"},
		{"no size", rate(0.039), 0, "model download cost unknown at $0.039/GB"},
	} {
		if got := modelTransfer(vast.Offer{InetDownCost: tc.rate}, tc.bytes); got != tc.want {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

// Decode the provider's own field, including its absent and null forms, and
// check the text a user sees before renting. The price must not change which
// offer is chosen or what --max-price accepts.
func TestTransferCostIsShownBeforeRenting(t *testing.T) {
	for _, tc := range []struct {
		name, field, want string
	}{
		{"known", `"inet_down_cost":0.039,`, "model download ~$0.59 at $0.039/GB"},
		{"far above the hourly rate", `"inet_down_cost":9,`, "model download ~$137.08 at $9/GB"},
		{"missing", "", "model download cost unknown"},
		{"null", `"inet_down_cost":null,`, "model download cost unknown"},
		{"text", `"inet_down_cost":"0.039",`, "model download cost unknown"},
		{"object", `"inet_down_cost":{},`, "model download cost unknown"},
		{"overflow", `"inet_down_cost":1e999,`, "model download cost unknown"},
		{"free", `"inet_down_cost":0,`, "model download ~$0.00 at $0/GB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			creates := 0
			mux := http.NewServeMux()
			mux.HandleFunc("/api/v0/bundles/", func(w http.ResponseWriter, _ *http.Request) {
				cheap, err := json.Marshal(p0Offer(7, 0.42))
				if err != nil {
					t.Error(err)
				}
				row := strings.Replace(string(cheap), `"inet_down_cost":null`, `"x":0`, 1)
				_, _ = fmt.Fprintf(w, `{"offers":[{%s%s]}`, tc.field, row[1:])
			})
			mux.HandleFunc("/api/v0/asks/", func(http.ResponseWriter, *http.Request) { creates++ })
			mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, vasttest.EmptyInventory)
			})
			srv := serializedProvider(mux)
			defer srv.Close()
			var out bytes.Buffer
			rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdin: strings.NewReader("no\n"), Stdout: &out, Stderr: ioDiscard{}}
			opt := upOptions(dir)
			opt.Yes = false
			if err := rt.Up(opt); err == nil || creates != 0 {
				t.Fatalf("creates=%d err=%v", creates, err)
			}
			text := out.String()
			prices, prompt, ok := strings.Cut(text, "offer 7: ")
			if !ok || strings.Count(prices, tc.want) != 4 || !strings.Contains(prices, "--max-price limits the hourly rate only") || !strings.Contains(prices, "runtime image") {
				t.Errorf("price summary:\n%s", text)
			}
			if !strings.Contains(prompt, "quoted $0.42/hr") || !strings.Contains(prompt, "not limited by --max-price: "+tc.want+", runtime image unknown") || !strings.HasSuffix(prompt, "rent this GPU? [y/N] ") {
				t.Errorf("confirmation:\n%s", prompt)
			}
		})
	}
}

func TestTransferCostDoesNotChangeTheChoice(t *testing.T) {
	expensive := vast.Rate(9)
	cheap := p0Offer(7, 0.20)
	other := p0Offer(9, 0.60)
	plain := vast.SummarizePrices([]vast.Offer{cheap, other}, 15e9)
	cheap.InetDownCost = &expensive
	priced := vast.SummarizePrices([]vast.Offer{cheap, other}, 15e9)
	if plain.ChosenOffer.ID != priced.ChosenOffer.ID || plain.Cheapest != priced.Cheapest {
		t.Fatalf("chosen %d became %d", plain.ChosenOffer.ID, priced.ChosenOffer.ID)
	}
	if size := catalog.DownloadBytes(catalog.Defaults()[2]); size <= 0 {
		t.Fatal("shipped model has no known size")
	}
}
