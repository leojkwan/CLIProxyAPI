package executor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// A Claude Code compaction request (adaptive thinking, effort "max") must reach
// the upstream at the catalog ceiling on every Claude request path.
func TestClaudeExecutor_CompactionMaxEffortClampsToCatalogCeiling(t *testing.T) {
	const model = "claude-effort-ceiling-test"
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient("test-effort-ceiling", "claude", []*registry.ModelInfo{{
		ID: model, Type: "claude",
		Thinking: &registry.ThinkingSupport{DynamicAllowed: true, Levels: []string{"low", "medium", "high", "xhigh"}},
	}})
	t.Cleanup(func() { reg.UnregisterClient("test-effort-ceiling") })

	run := func(path, effort string) ([]byte, error) {
		var upstreamBody []byte
		transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			upstreamBody, _ = io.ReadAll(req.Body)
			contentType := "application/json"
			body := `{"id":"msg_test","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","input_tokens":1,"usage":{"input_tokens":1,"output_tokens":1}}`
			if ojson.GetBytes(upstreamBody, "stream").Bool() {
				contentType, body = "text/event-stream", claudeIssue6698SSE
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
		})
		ctx := context.WithValue(context.Background(), "cliproxy.roundtripper", http.RoundTripper(transport))
		executor := NewClaudeExecutor(&config.Config{})
		auth := &cliproxyauth.Auth{Attributes: map[string]string{"api_key": "key-effort-ceiling"}}
		payload := []byte(`{"model":"` + model + `","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"` + effort + `"}}`)
		request := cliproxyexecutor.Request{Model: model, Payload: payload}
		options := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, OriginalRequest: payload, Stream: path == "stream"}
		var err error
		switch path {
		case "stream":
			var result *cliproxyexecutor.StreamResult
			if result, err = executor.ExecuteStream(ctx, auth, request, options); err == nil {
				for chunk := range result.Chunks {
					err = errors.Join(err, chunk.Err)
				}
			}
		case "count tokens":
			_, err = executor.CountTokens(ctx, auth, request, options)
		default:
			_, err = executor.Execute(ctx, auth, request, options)
		}
		return upstreamBody, err
	}

	for _, path := range []string{"execute", "stream", "count tokens"} {
		t.Run(path, func(t *testing.T) {
			upstreamBody, err := run(path, "max")
			if err != nil {
				t.Fatalf("effort max: error = %v, want clamped request", err)
			}
			if got := ojson.GetBytes(upstreamBody, "output_config.effort").String(); got != "xhigh" {
				t.Fatalf("upstream output_config.effort = %q, want xhigh; body=%s", got, upstreamBody)
			}
			if got := ojson.GetBytes(upstreamBody, "thinking.type").String(); got != "adaptive" {
				t.Fatalf("upstream thinking.type = %q, want adaptive; body=%s", got, upstreamBody)
			}

			upstreamBody, err = run(path, "bogus")
			var status interface{ StatusCode() int }
			if !errors.As(err, &status) || status.StatusCode() != http.StatusBadRequest {
				t.Fatalf("effort bogus: error = %v, want HTTP 400", err)
			}
			if upstreamBody != nil {
				t.Fatalf("effort bogus reached upstream: %s", upstreamBody)
			}
		})
	}
}
