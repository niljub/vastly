package session

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vasttest"
)

// The image reaches the paid request, so inspect the payload itself.
func TestLaunchPayloadPinsImage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	var req vast.CreateRequest
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(vasttest.Inventory(`[]`)))
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	_ = rt.Up(UpOptions{Model: catalog.Defaults()[2], Yes: true, MaxPrice: 1.2, Timeout: 5 * time.Second, EnvPath: filepath.Join(dir, ".env")})
	if !regexp.MustCompile(`^vllm/vllm-openai:v[0-9.]+-cu12[0-9]@sha256:[0-9a-f]{64}$`).MatchString(req.Image) {
		t.Fatalf("mutable or unexpected image %q", req.Image)
	}
}
