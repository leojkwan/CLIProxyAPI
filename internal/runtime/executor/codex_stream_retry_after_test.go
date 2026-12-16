package executor

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexSSEOverloadClientRetryAfterFormats(t *testing.T) {
	event := []byte(`{"headers":{"Retry-After":"7"}}`)
	const message = `{"error":{"code":"server_is_overloaded"}}`
	if got := helps.CodexSSEClientError(sdktranslator.FormatClaude, event, message); got != message {
		t.Fatalf("changed Claude error: %s", got)
	}
	if got := helps.CodexSSEClientError(sdktranslator.FormatCodex, event, message); ojson.Get(got, "error.headers.Retry-After").String() != "7" {
		t.Fatalf("missing Codex retry hint: %s", got)
	}
}

func TestCodexSSEOverloadClientRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name, event, key, want string
		timedOut               bool
	}{
		{"event only", `{"type":"error","headers":{"Retry-After":"7","X-Private":"hidden"},"error":{"code":"server_is_overloaded","message":"busy"},"sequence_number":3}`, "Retry-After", "7", false},
		{"bootstrap timed out", `{"type":"response.failed","headers":{"rEtRy-AfTeR":"7"},"response":{"error":{"code":"server_is_overloaded","message":"busy"}},"sequence_number":3}`, "Retry-After", "7", true},
		{"nested wins", `{"type":"error","headers":{"Retry-After":"9"},"error":{"code":"server_is_overloaded","headers":{"retry-after":"3"}}}`, "retry-after", "3", false},
		{"zero wins", `{"type":"error","headers":{"Retry-After":"9"},"error":{"code":"server_is_overloaded","headers":{"Retry-After":"0"}}}`, "Retry-After", "0", false},
		{"bad nested", `{"type":"error","headers":{"Retry-After":"7"},"error":{"code":"server_is_overloaded","headers":{"retry-after":"soon"}}}`, "retry-after", "7", false},
		{"bad event", `{"type":"error","headers":{"Retry-After":"later"},"error":{"code":"server_is_overloaded","headers":{"Retry-After":"7"}}}`, "Retry-After", "7", false},
		{"both invalid", `{"type":"error","headers":{"Retry-After":-1},"error":{"code":"server_is_overloaded","headers":{"Retry-After":"soon"}}}`, "Retry-After", "", false},
		{"neither", codexOverloadEvent, "Retry-After", "", false},
		{"date", `{"type":"error","headers":{"retry-after":"Wed, 21 Oct 2037 07:28:00 GMT"},"error":{"code":"server_is_overloaded"}}`, "Retry-After", "Wed, 21 Oct 2037 07:28:00 GMT", false},
		{"capacity", `{"type":"error","headers":{"retry-after":7},"error":{"code":"policy_capacity_unavailable"}}`, "Retry-After", "7", false},
		{"unrelated", `{"type":"error","headers":{"Retry-After":"7"},"error":{"code":"other"}}`, "Retry-After", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := "data: " + tc.event + "\n\n"
			if tc.timedOut {
				now := time.Unix(0, 0)
				t.Cleanup(setCodexBootstrapNowForTest(func() time.Time {
					now = now.Add(2 * time.Second)
					return now
				}))
			} else {
				stream = "data: " + codexCreatedEvent + "\n\ndata: " + codexInProgressEvent + "\n\n" + stream
			}
			ctx := context.WithValue(t.Context(), "cliproxy.roundtripper", codexAllocationTransport{stream: stream})
			req, opts := codexTestRequest()
			exec := NewCodexExecutor(codexBufferingConfigWithTimeout(tc.timedOut, "1s"))
			result, err := exec.ExecuteStream(ctx, codexTestAuth("https://example.invalid"), req, opts)
			if err != nil {
				t.Fatal(err)
			}
			_, streamErr := drainChunks(result)
			if streamErr == nil {
				t.Fatal("missing in-stream error")
			}
			wantCode := ojson.Get(tc.event, "error.code").String()
			if wantCode == "" {
				wantCode = ojson.Get(tc.event, "response.error.code").String()
			}
			for path, chunk := range map[string][]byte{
				"error":          handlers.BuildOpenAIResponsesStreamErrorChunk(http.StatusBadGateway, streamErr.Error(), 0),
				"response.error": handlers.BuildOpenAIResponsesStreamFailedChunk(http.StatusBadGateway, streamErr.Error(), 0),
			} {
				if ojson.GetBytesNoCopy(chunk, path+".code").String() != wantCode || ojson.GetBytesNoCopy(chunk, "sequence_number").Int() != ojson.Get(tc.event, "sequence_number").Int() {
					t.Errorf("lost error code or sequence number: %s", chunk)
				}
				if got := ojson.GetBytesNoCopy(chunk, path+".headers."+tc.key).String(); got != tc.want || strings.Contains(string(chunk), "hidden") {
					t.Errorf("want Retry-After %q only, got %s", tc.want, chunk)
				}
			}
		})
	}
}
