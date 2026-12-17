package executor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type trackingSSEBody struct {
	reader  io.Reader
	closed  atomic.Bool
	closeCh chan struct{}
}

func newTrackingSSEBody(stream string) *trackingSSEBody {
	return &trackingSSEBody{
		reader:  strings.NewReader(stream),
		closeCh: make(chan struct{}),
	}
}

func (b *trackingSSEBody) Read(p []byte) (int, error) {
	return b.reader.Read(p)
}

func (b *trackingSSEBody) Close() error {
	if b.closed.CompareAndSwap(false, true) {
		close(b.closeCh)
	}
	return nil
}

type trackingSSETransport struct {
	body *trackingSSEBody
}

func (tr trackingSSETransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       tr.body,
		Request:    req,
	}, nil
}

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

func TestCodexSSEClientErrorEdgeCases(t *testing.T) {
	t.Run("nil and malformed inputs do not panic or corrupt", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			event   []byte
			message string
			want    string
		}{
			{"nil event and empty message", nil, "", ""},
			{"malformed message json", []byte(`{"headers":{"Retry-After":"7"}}`), `{"error":{"code":"server_is_overloaded"`, `{"error":{"code":"server_is_overloaded"`},
			{"malformed event json", []byte(`{"headers":`), `{"error":{"code":"server_is_overloaded"}}`, `{"error":{"code":"server_is_overloaded"}}`},
			{"non-object event headers array", []byte(`{"headers":["7"]}`), `{"error":{"code":"server_is_overloaded"}}`, `{"error":{"code":"server_is_overloaded"}}`},
			{"non-object event headers null", []byte(`{"headers":null}`), `{"error":{"code":"server_is_overloaded"}}`, `{"error":{"code":"server_is_overloaded"}}`},
			{"non-scalar event retry-after object", []byte(`{"headers":{"Retry-After":{"seconds":7}}}`), `{"error":{"code":"server_is_overloaded"}}`, `{"error":{"code":"server_is_overloaded"}}`},
			{"non-scalar event retry-after bool", []byte(`{"headers":{"Retry-After":true}}`), `{"error":{"code":"server_is_overloaded"}}`, `{"error":{"code":"server_is_overloaded"}}`},
			{"float retry-after rejected", []byte(`{"headers":{"Retry-After":"7.5"}}`), `{"error":{"code":"server_is_overloaded"}}`, `{"error":{"code":"server_is_overloaded"}}`},
			{"plus-prefixed retry-after rejected", []byte(`{"headers":{"Retry-After":"+7"}}`), `{"error":{"code":"server_is_overloaded"}}`, `{"error":{"code":"server_is_overloaded"}}`},
			{"overflow uint64 retry-after rejected", []byte(`{"headers":{"Retry-After":"999999999999999999999999999"}}`), `{"error":{"code":"server_is_overloaded"}}`, `{"error":{"code":"server_is_overloaded"}}`},
			{"non-object nested headers without fallback unchanged", nil, `{"error":{"code":"server_is_overloaded","headers":[]}}`, `{"error":{"code":"server_is_overloaded","headers":[]}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := helps.CodexSSEClientError(sdktranslator.FormatOpenAIResponse, tc.event, tc.message); got != tc.want {
					t.Fatalf("got %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("non-object error headers replaced when event provides valid fallback", func(t *testing.T) {
		event := []byte(`{"headers":{"Retry-After":"11"}}`)
		for _, rawHeaders := range []string{`[]`, `["bad"]`, `null`, `"corrupt"`, `123`} {
			msg := `{"error":{"code":"server_is_overloaded","headers":` + rawHeaders + `}}`
			got := helps.CodexSSEClientError(sdktranslator.FormatOpenAIResponse, event, msg)
			if !ojson.Valid(got) {
				t.Fatalf("headers=%s produced invalid json: %s", rawHeaders, got)
			}
			if val := ojson.Get(got, "error.headers.Retry-After").String(); val != "11" {
				t.Fatalf("headers=%s got Retry-After=%q, full=%s", rawHeaders, val, got)
			}
		}
	})

	t.Run("duplicate case-variant nested keys cleaned deterministically", func(t *testing.T) {
		// Both invalid, no fallback -> both removed, sibling preserved.
		got := helps.CodexSSEClientError(
			sdktranslator.FormatOpenAIResponse,
			[]byte(`{"headers":{"Retry-After":"nope"}}`),
			`{"error":{"code":"server_is_overloaded","headers":{"Retry-After":"soon","retry-after":"bad","x-keep":"yes"}}}`,
		)
		if !ojson.Valid(got) {
			t.Fatalf("invalid json: %s", got)
		}
		if ojson.Get(got, "error.headers.Retry-After").Exists() || ojson.Get(got, "error.headers.retry-after").Exists() {
			t.Fatalf("expected all invalid Retry-After keys removed: %s", got)
		}
		if ojson.Get(got, "error.headers.x-keep").String() != "yes" {
			t.Fatalf("lost sibling header: %s", got)
		}

		// Invalid first key + valid second key -> invalid duplicate removed, valid kept.
		got = helps.CodexSSEClientError(
			sdktranslator.FormatOpenAIResponse,
			[]byte(`{"headers":{"Retry-After":"99"}}`),
			`{"error":{"code":"server_is_overloaded","headers":{"Retry-After":"soon","retry-after":"5","x-keep":"yes"}}}`,
		)
		if !ojson.Valid(got) {
			t.Fatalf("invalid json: %s", got)
		}
		if ojson.Get(got, "error.headers.Retry-After").Exists() {
			t.Fatalf("stale invalid duplicate key remained: %s", got)
		}
		if ojson.Get(got, "error.headers.retry-after").String() != "5" || ojson.Get(got, "error.headers.x-keep").String() != "yes" {
			t.Fatalf("unexpected headers: %s", got)
		}

		// Both invalid + valid event fallback -> single valid key written, no stale invalid key.
		got = helps.CodexSSEClientError(
			sdktranslator.FormatOpenAIResponse,
			[]byte(`{"headers":{"Retry-After":"12"}}`),
			`{"error":{"code":"server_is_overloaded","headers":{"Retry-After":"soon","retry-after":"bad"}}}`,
		)
		if !ojson.Valid(got) {
			t.Fatalf("invalid json: %s", got)
		}
		if ojson.Get(got, "error.headers.retry-after").Exists() || ojson.Get(got, "error.headers.Retry-After").String() != "12" {
			t.Fatalf("expected single replaced Retry-After=12, got %s", got)
		}
	})

	t.Run("numeric or padded nested Retry-After normalized to string", func(t *testing.T) {
		for _, msg := range []string{
			`{"error":{"code":"server_is_overloaded","headers":{"retry-after":7}}}`,
			`{"error":{"code":"server_is_overloaded","headers":{"retry-after":"  7  "}}}`,
		} {
			got := helps.CodexSSEClientError(sdktranslator.FormatOpenAIResponse, nil, msg)
			res := ojson.Get(got, "error.headers.retry-after")
			if res.Type != ojson.String || res.String() != "7" {
				t.Fatalf("expected trimmed string \"7\", got type=%v raw=%s full=%s", res.Type, res.Raw, got)
			}
		}
	})

	t.Run("body.headers fallback and case-insensitive code", func(t *testing.T) {
		event := []byte(`{"type":"error","body":{"headers":{"retry-after":"15"},"error":{"code":"SERVER_IS_OVERLOADED"}}}`)
		msg := `{"error":{"code":" SERVER_IS_OVERLOADED "}}`
		got := helps.CodexSSEClientError(sdktranslator.FormatOpenAIResponse, event, msg)
		if ojson.Get(got, "error.headers.Retry-After").String() != "15" {
			t.Fatalf("expected body.headers fallback Retry-After=15, got %s", got)
		}
	})
}

func TestCodexSSEOverloadClientRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name, event, key, want string
		timedOut               bool
		wantInternalRetry      time.Duration
		checkInternalRetry     bool
	}{
		{"event only", `{"type":"error","headers":{"Retry-After":"7","X-Private":"hidden"},"error":{"code":"server_is_overloaded","message":"busy"},"sequence_number":3}`, "Retry-After", "7", false, 7 * time.Second, true},
		{"bootstrap timed out", `{"type":"response.failed","headers":{"rEtRy-AfTeR":"7"},"response":{"error":{"code":"server_is_overloaded","message":"busy"}},"sequence_number":3}`, "Retry-After", "7", true, 7 * time.Second, true},
		{"nested wins", `{"type":"error","headers":{"Retry-After":"9"},"error":{"code":"server_is_overloaded","headers":{"retry-after":"3"}}}`, "retry-after", "3", false, 9 * time.Second, true},
		{"zero wins", `{"type":"error","headers":{"Retry-After":"9"},"error":{"code":"server_is_overloaded","headers":{"Retry-After":"0"}}}`, "Retry-After", "0", false, 9 * time.Second, true},
		{"bad nested", `{"type":"error","headers":{"Retry-After":"7"},"error":{"code":"server_is_overloaded","headers":{"retry-after":"soon"}}}`, "retry-after", "7", false, 7 * time.Second, true},
		{"bad event", `{"type":"error","headers":{"Retry-After":"later"},"error":{"code":"server_is_overloaded","headers":{"Retry-After":"7"}}}`, "Retry-After", "7", false, 0, false},
		{"both invalid", `{"type":"error","headers":{"Retry-After":-1},"error":{"code":"server_is_overloaded","headers":{"Retry-After":"soon"}}}`, "Retry-After", "", false, 0, false},
		{"neither", codexOverloadEvent, "Retry-After", "", false, 0, false},
		{"date", `{"type":"error","headers":{"retry-after":"Wed, 21 Oct 2037 07:28:00 GMT"},"error":{"code":"server_is_overloaded"}}`, "Retry-After", "Wed, 21 Oct 2037 07:28:00 GMT", false, 0, false},
		{"capacity", `{"type":"error","headers":{"retry-after":7},"error":{"code":"policy_capacity_unavailable"}}`, "Retry-After", "7", false, 7 * time.Second, true},
		{"body headers", `{"type":"error","body":{"headers":{"Retry-After":"14"},"error":{"code":"server_is_overloaded","message":"busy"}},"sequence_number":3}`, "Retry-After", "14", false, 14 * time.Second, true},
		{"unrelated", `{"type":"error","headers":{"Retry-After":"7"},"error":{"code":"other"}}`, "Retry-After", "", false, 0, false},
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
			body := newTrackingSSEBody(stream)
			ctx := context.WithValue(t.Context(), "cliproxy.roundtripper", trackingSSETransport{body: body})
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
			select {
			case <-body.closeCh:
			case <-time.After(2 * time.Second):
				t.Fatal("upstream SSE response body was not closed")
			}
			if tc.checkInternalRetry {
				var retry interface{ RetryAfter() *time.Duration }
				if !errors.As(streamErr, &retry) || retry.RetryAfter() == nil || *retry.RetryAfter() != tc.wantInternalRetry {
					t.Fatalf("internal RetryAfter() = %v, want %v", retry, tc.wantInternalRetry)
				}
			}
			wantCode := ojson.Get(tc.event, "error.code").String()
			if wantCode == "" {
				wantCode = ojson.Get(tc.event, "response.error.code").String()
			}
			if wantCode == "" {
				wantCode = ojson.Get(tc.event, "body.error.code").String()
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

func TestCodexSSEBootstrapFailoverAndCancelCloseBody(t *testing.T) {
	t.Run("bootstrap failover closes body and preserves top-level retry-after", func(t *testing.T) {
		stream := "data: " + codexCreatedEvent + "\n\n" +
			"data: " + codexInProgressEvent + "\n\n" +
			`data: {"type":"error","headers":{"Retry-After":"42"},"error":{"code":"server_is_overloaded","message":"busy","headers":{"retry-after":"3"}}}` + "\n\n"
		body := newTrackingSSEBody(stream)
		ctx := context.WithValue(t.Context(), "cliproxy.roundtripper", trackingSSETransport{body: body})
		req, opts := codexTestRequest()
		exec := NewCodexExecutor(codexBufferingConfigWithTimeout(true, "5s"))

		result, err := exec.ExecuteStream(ctx, codexTestAuth("https://example.invalid"), req, opts)
		if err == nil {
			t.Fatal("expected bootstrap failover error")
		}
		if result != nil {
			t.Fatal("expected nil StreamResult on bootstrap failover")
		}
		if !body.closed.Load() {
			t.Fatal("upstream SSE body was not closed before bootstrap failover return")
		}
		if got := statusCodeFromTestError(t, err); got != http.StatusServiceUnavailable {
			t.Fatalf("StatusCode() = %d, want 503", got)
		}
		assertIssue7600RetryAfter(t, err, 42*time.Second)
	})

	t.Run("mid-stream context cancel exits goroutine and closes body without draining", func(t *testing.T) {
		stream := "data: " + codexCreatedEvent + "\n\n" +
			"data: " + codexInProgressEvent + "\n\n" +
			`data: {"type":"error","headers":{"Retry-After":"7"},"error":{"code":"server_is_overloaded","message":"busy"}}` + "\n\n"
		body := newTrackingSSEBody(stream)
		ctx, cancel := context.WithCancel(t.Context())
		reqCtx := context.WithValue(ctx, "cliproxy.roundtripper", trackingSSETransport{body: body})
		req, opts := codexTestRequest()
		exec := NewCodexExecutor(codexBufferingConfig(false))

		result, err := exec.ExecuteStream(reqCtx, codexTestAuth("https://example.invalid"), req, opts)
		if err != nil {
			t.Fatal(err)
		}
		// Cancel before draining result.Chunks to verify the background goroutine exits and closes body.
		cancel()
		select {
		case <-body.closeCh:
		case <-time.After(2 * time.Second):
			t.Fatal("streaming goroutine did not exit and close body after context cancel")
		}
		for range result.Chunks {
		}
	})
}
