package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/middleware"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/openai"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

type contextOverflowExecutor struct {
	mockServerStreamingCaptureExecutor
}
type contextOverflowError struct{}

func (contextOverflowError) StatusCode() int { return http.StatusBadRequest }
func (contextOverflowError) Error() string {
	return `{"error":{"code":"context_too_large","message":"Your input exceeds the context window of this model.","type":"invalid_request_error"}}`
}

func (*contextOverflowExecutor) ExecuteStream(context.Context, *auth.Auth, executor.Request, executor.Options) (*executor.StreamResult, error) {
	chunks := make(chan executor.StreamChunk, 3)
	chunks <- executor.StreamChunk{Payload: []byte("data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n")}
	chunks <- executor.StreamChunk{Payload: []byte("data: {\"type\":\"response.in_progress\",\"response\":{\"id\":\"r\"}}\n\n")}
	chunks <- executor.StreamChunk{Err: contextOverflowError{}}
	close(chunks)
	return &executor.StreamResult{Chunks: chunks}, nil
}

func TestResponsesContextOverflowAfterProgress(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mgr := auth.NewManager(nil, nil, nil)
	ex := &contextOverflowExecutor{}
	mgr.RegisterExecutor(ex)
	a := &auth.Auth{ID: "synthetic-overflow", Provider: ex.Identifier(), Status: auth.StatusActive}
	if _, err := mgr.Register(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	registry.GetGlobalRegistry().RegisterClient(a.ID, a.Provider, []*registry.ModelInfo{{ID: "synthetic-overflow"}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(a.ID) })

	h := openai.NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, mgr))
	for _, tc := range []struct {
		name, client, encoding, event, errorPath string
	}{
		{"t3", "T3 Code/0.177.1", "zstd", "error", "error"},
		{"codex", "codex_cli_rs/0.177.1", "gzip", "response.failed", "response.error"},
		{"identity", "T3 Code/0.177.1", "", "error", "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			router := gin.New()
			router.Use(middleware.RequestLoggingMiddleware(logging.NewFileRequestLogger(false, dir, "", 10)))
			router.Use(responseCompressionMiddleware(&config.Config{}))
			router.POST("/v1/responses", h.Responses)
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"synthetic-overflow","stream":true,"input":"test"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", tc.client)
			req.Header.Set("Accept-Encoding", tc.encoding)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			encoding := rec.Header().Get("Content-Encoding")
			if rec.Code != http.StatusOK || encoding != tc.encoding {
				t.Fatalf("status=%d encoding=%q", rec.Code, encoding)
			}
			body := compressionTestBody(t, encoding, rec.Body.Bytes())
			progress, errorData, ok := strings.Cut(string(body), "event: "+tc.event+"\ndata: ")
			if !ok || !strings.Contains(progress, "response.in_progress") || strings.Contains(string(body), "response.completed") {
				t.Fatalf("missing terminal failure after progress: %s", body)
			}
			payload := strings.TrimSpace(errorData)
			if !ojson.Valid(payload) || ojson.Get(payload, "type").String() != tc.event || ojson.Get(payload, tc.errorPath+".code").String() != "context_length_exceeded" || ojson.Get(payload, "sequence_number").Int() != 2 {
				t.Fatalf("unexpected terminal payload: %s", payload)
			}
			logs, err := filepath.Glob(filepath.Join(dir, "*.log"))
			if err != nil || len(logs) != 1 {
				t.Fatalf("log files: %d, %v", len(logs), err)
			}
			logBody, err := os.ReadFile(logs[0])
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(logBody, []byte("HTTP Status: 400")) || !bytes.Contains(logBody, []byte("context_too_large")) || bytes.Contains(logBody, []byte("DECOMPRESSION ERROR")) {
				t.Error("expected the original API rejection and no partial frame decode")
			}
			if encoding == "" && !bytes.Contains(logBody, []byte("context_length_exceeded")) {
				t.Error("missing readable uncompressed response suffix")
			}
		})
	}
}

func TestResponsesStreamContextCodes(t *testing.T) {
	for _, tc := range []struct{ name, input, want, wantMsg string }{
		{"top level", `{"code":"context_too_large","message":"full"}`, "context_length_exceeded", "full"},
		{"top level uppercase", `{"code":" CONTEXT_TOO_LARGE ","message":"full"}`, "context_length_exceeded", "full"},
		{"top level empty message", `{"code":"context_too_large"}`, "context_length_exceeded", "context_length_exceeded"},
		{"nested", `{"response":{"error":{"code":"context_too_large","message":"full"}}}`, "context_length_exceeded", "full"},
		{"body error", `{"body":{"error":{"code":"context_too_large","message":"full"}}}`, "context_length_exceeded", "full"},
		{"nested uppercase empty message", `{"error":{"code":"CONTEXT_TOO_LARGE"}}`, "context_length_exceeded", "context_length_exceeded"},
		{"canonical", `{"error":{"code":"context_length_exceeded","message":"full"}}`, "context_length_exceeded", "full"},
		{"unrelated", `{"error":{"code":"other","message":"context_too_large"}}`, "other", "context_too_large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plain := handlers.BuildOpenAIResponsesStreamErrorChunk(http.StatusBadRequest, tc.input, 7)
			failed := handlers.BuildOpenAIResponsesStreamFailedChunk(http.StatusBadRequest, tc.input, 7)
			if ojson.GetBytesNoCopy(plain, "error.code").String() != tc.want || ojson.GetBytesNoCopy(failed, "response.error.code").String() != tc.want {
				t.Fatalf("expected code %s, got %s and %s", tc.want, plain, failed)
			}
			if ojson.GetBytesNoCopy(plain, "error.message").String() != tc.wantMsg || ojson.GetBytesNoCopy(failed, "response.error.message").String() != tc.wantMsg {
				t.Fatalf("expected message %q, got %s and %s", tc.wantMsg, plain, failed)
			}
		})
	}
}

type failAfterFirstWriteRecorder struct {
	*httptest.ResponseRecorder
	writes int
}

func (r *failAfterFirstWriteRecorder) Write(p []byte) (int, error) {
	r.writes++
	if r.writes > 1 {
		return 0, errors.New("broken pipe")
	}
	return r.ResponseRecorder.Write(p)
}

func TestResponseWriterErrorOnlyPartialCompressedBodyGuard(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("partial compressed suffix skipped even when trailing write fails", func(t *testing.T) {
		dir := t.TempDir()
		router := gin.New()
		router.Use(middleware.RequestLoggingMiddleware(logging.NewFileRequestLogger(false, dir, "", 10)))
		router.POST("/v1/responses", func(c *gin.Context) {
			c.Header("Content-Encoding", "gzip")
			c.Header("Content-Type", "text/event-stream")
			c.Status(http.StatusOK)
			// First write succeeds (10-byte gzip header) while no error is recorded yet.
			_, _ = c.Writer.Write([]byte{0x1f, 0x8b, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xff})
			// Error occurs mid-stream, then a larger compressed suffix fails with broken pipe
			// so underlying Size() (10) < buffered body.Len() (40).
			c.Set("API_RESPONSE_ERROR", []*interfaces.ErrorMessage{{
				StatusCode: http.StatusBadRequest,
				Error:      errors.New(`{"error":{"code":"context_too_large","message":"too big"}}`),
			}})
			_, _ = c.Writer.Write(bytes.Repeat([]byte{0xaa}, 40))
		})

		rec := &failAfterFirstWriteRecorder{ResponseRecorder: httptest.NewRecorder()}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"stream":true}`))
		router.ServeHTTP(rec, req)

		logs, err := filepath.Glob(filepath.Join(dir, "*.log"))
		if err != nil || len(logs) != 1 {
			t.Fatalf("log files: %d, %v", len(logs), err)
		}
		logBody, err := os.ReadFile(logs[0])
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(logBody, []byte("DECOMPRESSION ERROR")) {
			t.Fatalf("unexpected partial frame decompression error in log:\n%s", logBody)
		}
		if !bytes.Contains(logBody, []byte("context_too_large")) {
			t.Fatalf("expected original API error in log:\n%s", logBody)
		}
	})

	t.Run("complete compressed error response still logs and decompresses", func(t *testing.T) {
		dir := t.TempDir()
		router := gin.New()
		router.Use(middleware.RequestLoggingMiddleware(logging.NewFileRequestLogger(false, dir, "", 10)))
		router.POST("/v1/responses", func(c *gin.Context) {
			var compressed bytes.Buffer
			gz := gzip.NewWriter(&compressed)
			_, _ = gz.Write([]byte(`{"error":{"code":"context_length_exceeded","message":"full compressed error"}}`))
			_ = gz.Close()
			c.Header("Content-Encoding", "gzip")
			c.Header("Content-Type", "application/json")
			c.Data(http.StatusBadRequest, "application/json", compressed.Bytes())
		})

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"stream":false}`))
		router.ServeHTTP(rec, req)

		logs, err := filepath.Glob(filepath.Join(dir, "*.log"))
		if err != nil || len(logs) != 1 {
			t.Fatalf("log files: %d, %v", len(logs), err)
		}
		logBody, err := os.ReadFile(logs[0])
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(logBody, []byte("DECOMPRESSION ERROR")) {
			t.Fatalf("unexpected decompression error on complete gzip body:\n%s", logBody)
		}
		if !bytes.Contains(logBody, []byte("full compressed error")) {
			t.Fatalf("expected decompressed complete error body in log:\n%s", logBody)
		}
	})

	t.Run("explicit identity Content-Encoding preserves readable suffix", func(t *testing.T) {
		dir := t.TempDir()
		router := gin.New()
		router.Use(middleware.RequestLoggingMiddleware(logging.NewFileRequestLogger(false, dir, "", 10)))
		router.POST("/v1/responses", func(c *gin.Context) {
			c.Header("Content-Encoding", "identity")
			c.Header("Content-Type", "text/event-stream")
			c.Status(http.StatusOK)
			_, _ = c.Writer.Write([]byte("data: {\"type\":\"response.in_progress\"}\n\n"))
			c.Set("API_RESPONSE_ERROR", []*interfaces.ErrorMessage{{
				StatusCode: http.StatusBadRequest,
				Error:      errors.New(`{"error":{"code":"context_too_large"}}`),
			}})
			_, _ = c.Writer.Write([]byte("event: error\ndata: {\"error\":{\"code\":\"context_length_exceeded\"}}\n\n"))
		})

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"stream":true}`))
		router.ServeHTTP(rec, req)

		logs, err := filepath.Glob(filepath.Join(dir, "*.log"))
		if err != nil || len(logs) != 1 {
			t.Fatalf("log files: %d, %v", len(logs), err)
		}
		logBody, err := os.ReadFile(logs[0])
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(logBody, []byte("DECOMPRESSION ERROR")) {
			t.Fatalf("unexpected decompression error:\n%s", logBody)
		}
		if !bytes.Contains(logBody, []byte("context_length_exceeded")) {
			t.Fatalf("expected readable identity suffix in log:\n%s", logBody)
		}
	})
}
