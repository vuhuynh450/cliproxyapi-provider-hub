// Command hub-smoke exercises the plugin core out-of-host: it constructs
// the same Service the .so uses, but with the Direct (net/http) transport,
// pointed at a real or mock upstream. It exists to smoke-test config,
// credential and executor wiring without a running CLIProxyAPI host.
//
// Usage: hub-smoke -base-url http://127.0.0.1:9901 -key oc-key-1 -model m1 [-stream]
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

type noopHost struct{}

func (noopHost) EmitStream(_ string, payload []byte) error {
	os.Stdout.Write(payload)
	os.Stdout.Write([]byte("\n"))
	return nil
}
func (noopHost) CloseOutput(_, msg string) {
	if msg != "" {
		fmt.Fprintln(os.Stderr, "stream closed with error:", msg)
	}
}
func (noopHost) Log(level, msg string) { fmt.Fprintf(os.Stderr, "[%s] %s\n", level, msg) }
func (noopHost) AuthList() ([]core.AuthFileEntry, error) {
	return nil, nil
}
func (noopHost) AuthSave(_ string, _ json.RawMessage) (string, error) {
	return "", fmt.Errorf("auth save unavailable out-of-host")
}

// ModelCaller has no host to call out-of-process; nil tells the router it
// is unavailable (the smoke binary never configures virtual models anyway).
func (noopHost) ModelCaller() upstream.Caller { return nil }

func main() {
	baseURL := flag.String("base-url", "http://127.0.0.1:9901", "upstream base URL")
	key := flag.String("key", "oc-key-1", "upstream key")
	model := flag.String("model", "m1", "upstream model")
	stream := flag.Bool("stream", false, "use execute_stream")
	instance := flag.String("instance", "ollama-cloud", "instance id")
	flag.Parse()

	svc := core.New(noopHost{}, "smoke", core.Options{
		Upstream: upstream.NewDirect(&http.Client{}),
		SkipMint: true,
	})
	cfg := fmt.Sprintf(`enabled: true
instances:
  %s:
    adapter: openai-chat
    base-url: %q
    keys: [%q]
    models: [%q]
`, *instance, *baseURL, *key, *model)
	if err := svc.Configure([]byte(cfg), true); err != nil {
		fmt.Fprintln(os.Stderr, "configure:", err)
		os.Exit(1)
	}

	storage := []byte(fmt.Sprintf(`{"type":"provider-hub","kind":"provider-hub","instance":%q,"upstream_key":%q}`,
		*instance, *key))
	req := executor.ExecRequest{
		AuthID:         "smoke",
		Model:          *instance + "/" + *model,
		Payload:        []byte(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, *instance+"/"+*model)),
		StorageJSON:    storage,
		AuthAttributes: map[string]string{"instance": *instance},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if *stream {
		headers, err := svc.ExecuteStream(ctx, req, "smoke-stream")
		if err != nil {
			fmt.Fprintln(os.Stderr, "execute_stream:", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "stream opened; headers=%v\n", headers)
		time.Sleep(3 * time.Second) // pump runs on a goroutine
		return
	}
	resp, err := svc.Execute(ctx, req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "execute:", err)
		os.Exit(1)
	}
	os.Stdout.Write(resp.Payload)
	os.Stdout.Write([]byte("\n"))
}
