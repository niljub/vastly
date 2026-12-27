package launch

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/vasttest"
)

func TestDiskGBHeadroom(t *testing.T) {
	gguf := catalog.Defaults()[0] // ~36.2 GB
	if got := DiskGB(gguf); got != 57 {
		t.Fatalf("llama disk=%d want 57", got)
	}
	v7 := catalog.Defaults()[2] // ~15.2 GB
	if got := DiskGB(v7); got != 56 {
		t.Fatalf("vllm 7b disk=%d want 56", got)
	}
	v32 := catalog.Defaults()[1] // ~65.5 GB
	if got := DiskGB(v32); got != 106 {
		t.Fatalf("vllm 32b disk=%d want 106", got)
	}
	if got := ResolveDiskGB(gguf, 80); got != 80 {
		t.Fatalf("override=%d", got)
	}
}

func TestOnstartLlamaAndVLLM(t *testing.T) {
	g := catalog.Defaults()[0]
	s := Onstart(g, 8192, "vk-secret", "")
	if !strings.Contains(s, "--jinja") || !strings.Contains(s, "aria2c -x16") {
		t.Fatal(s)
	}
	if strings.Contains(s, "0.0.0.0") {
		t.Fatal("tunnel mode should bind localhost")
	}
	v := catalog.Defaults()[2]
	if !strings.Contains(Onstart(v, 8192, "vk", ""), "HF_HUB_ENABLE_HF_TRANSFER") {
		t.Fatal("vllm should enable hf_transfer")
	}
	gTok := Onstart(g, 8192, "vk-secret", "hf_xxx")
	if !strings.Contains(gTok, `Authorization: Bearer $HF_TOKEN`) {
		t.Fatal("gguf download should send HF_TOKEN")
	}
	if strings.Contains(gTok, "hf_xxx") && !strings.Contains(gTok, "export HF_TOKEN=") {
		t.Fatal("token should only appear as the exported env assignment")
	}
	s = Onstart(v, 8192, "vk-secret", "hf_xxx")
	if !strings.Contains(s, "--enable-auto-tool-choice") || !strings.Contains(s, "hermes") {
		t.Fatal(s)
	}
	if strings.Contains(s, "0.0.0.0") || !strings.Contains(s, "--host 127.0.0.1") {
		t.Fatal("server must bind localhost for the SSH tunnel")
	}
	env := Env(v, "vk", "")
	for k := range env {
		if strings.HasPrefix(k, "-p ") {
			t.Fatalf("public port mapping must not be requested: %s", k)
		}
	}
}

func TestLaunchPinsPreparedModel(t *testing.T) {
	for _, m := range catalog.Defaults() {
		m.Revision = strings.Repeat("a", 40)
		script := Onstart(m, 8192, "synthetic-key", "")
		if strings.Contains(script, "HF_TOKEN") || strings.Contains(script, "HUGGING_FACE_HUB_TOKEN") {
			t.Fatal("public model launch contains model-host credential")
		}
		if m.Backend == "llamacpp" {
			if strings.Count(script, "/resolve/"+m.Revision+"/") != len(m.Files) || strings.Contains(script, "--hf-repo") || !strings.Contains(script, "--alias '"+m.Name+"'") {
				t.Fatal("GGUF must load only checked artifacts and advertise the exported alias")
			}
		} else if !strings.Contains(script, "--revision '"+m.Revision+"'") {
			t.Fatal("vLLM must use prepared revision")
		}
	}
}

// Use shell functions for every command in the snippet. An empty PATH also
// prevents the shell from reaching a real program if the snippet changes.
func TestWatchdogLease(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("requires bash")
	}
	for _, tc := range []struct {
		name, age, status, body string
		deletes                 int
		want                    string
	}{
		{"healthy", "900", "200", `{"instances": {"id":23}}`, 0, "healthy"},
		{"gone", "901", "200", vasttest.NoInstance, 1, "GET"},
		{"still-present", "901", "200", `{"instances": {"id":23}}`, 60, "unresolved"},
		{"invalid-key", "901", "404", vasttest.InvalidKey, 60, "unresolved"},
		{"no-key", "901", "403", vasttest.LoginRequired, 60, "unresolved"},
		{"empty-404", "901", "404", "", 60, "unresolved"},
		{"null-with-error-status", "901", "503", vasttest.NoInstance, 60, "unresolved"},
		{"failed-envelope", "901", "200", `{"success":false,"instances":null}`, 60, "unresolved"},
		{"malformed", "901", "200", `{"instances": null`, 60, "unresolved"},
		{"unavailable", "901", "000", "", 60, "unresolved"},
		{"missing-key", "901", "503", "", 0, "watchdog unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const fake = `set -euo pipefail
touch(){ :; }
ticks=0
sleep(){
  if [ "$1" = 30 ]; then
    ticks=$((ticks+1))
    if [ "$ticks" -gt 1 ]; then echo healthy; exit 0; fi
  fi
}
date(){ echo "$AGE"; }
stat(){ echo 0; }
curl(){
  case " $* " in
    *" --connect-timeout 5 --max-time 15 "*) ;;
    *) echo unbounded >&2; return 1;;
  esac
  case " $* " in
    *" -X DELETE "*) echo DELETE >&2; echo 200;;
    *" -X GET "*) echo GET >&2; printf '%s\n%s' "$BODY" "$STATUS";;
    *) return 1;;
  esac
}
`
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			script := strings.ReplaceAll(watchdogScript(), "https://console.vast.ai", "http://127.0.0.1:1")
			script = strings.ReplaceAll(script, "/tmp/", t.TempDir()+"/")
			cmd := exec.CommandContext(ctx, bash, "-c", fake+script+"wait $!\n")
			cmd.Env = []string{"PATH=/nonexistent", "AGE=" + tc.age, "STATUS=" + tc.status, "BODY=" + tc.body, "CONTAINER_ID=23"}
			if tc.name != "missing-key" {
				cmd.Env = append(cmd.Env, "CONTAINER_API_KEY=synthetic")
			}
			out, err := cmd.CombinedOutput()
			if (err != nil) != (tc.deletes > 1 || tc.name == "missing-key") || strings.Count(string(out), "DELETE") != tc.deletes || !strings.Contains(string(out), tc.want) || strings.Contains(string(out), "synthetic") {
				t.Fatalf("unexpected watchdog outcome %q (%v)", out, err)
			}
		})
	}
}

// Run the check that up sends against the real script and a real process.
func TestWatchdogCheck(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("requires bash on Unix")
	}
	for _, tc := range []struct {
		name, key, after string
		running          bool
	}{
		{"running", "synthetic", "", true},
		{"missing-key", "", "wait $! || true\n", false},
		{"killed", "synthetic", "kill $!; wait $! || true\n", false},
		{"never-started", "synthetic", "kill $!; rm /tmp/vastly-watchdog\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			script := "set -euo pipefail\ncurl(){ return 1; }\nsleep(){ while :; do command sleep 0.05; done; }\n" + watchdogScript() + tc.after +
				"pid=$!\nif sh -c '" + WatchdogCheck + "'; then echo RUNNING; else echo ABSENT; fi\nkill $pid 2>/dev/null || true\n"
			cmd := exec.CommandContext(ctx, bash, "-c", strings.ReplaceAll(script, "/tmp/", t.TempDir()+"/"))
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "CONTAINER_ID=23", "CONTAINER_API_KEY=" + tc.key}
			out, err := cmd.CombinedOutput()
			if err != nil || strings.Contains(string(out), "RUNNING") != tc.running || strings.Contains(string(out), "ABSENT") == tc.running {
				t.Fatalf("unexpected check result %q (%v)", out, err)
			}
		})
	}
}
