package middleware

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
)

func TestDeferredRequestBodyCaptureReleasesMemBufAfterSpill(t *testing.T) {
	payload := bytes.Repeat([]byte("Z"), int(maxErrorOnlyCapturedRequestBodyBytes)+512*1024)
	logger := logging.NewFileRequestLogger(false, t.TempDir(), "", 10)
	req, errReq := http.NewRequest(http.MethodPost, "http://example.com/v1/responses", io.NopCloser(bytes.NewReader(payload)))
	if errReq != nil {
		t.Fatalf("NewRequest: %v", errReq)
	}
	req.ContentLength = int64(len(payload))
	info := &RequestInfo{}
	capture := attachDeferredRequestBodyCapture(req, logger, info, false, false)
	if capture == nil {
		t.Fatal("expected deferredRequestBodyCapture")
	}
	defer capture.Cleanup()

	readAll, errRead := io.ReadAll(req.Body)
	if errRead != nil {
		t.Fatalf("ReadAll: %v", errRead)
	}
	if !bytes.Equal(readAll, payload) {
		t.Fatalf("read %d bytes, want %d", len(readAll), len(payload))
	}
	if capture.source == nil {
		t.Fatal("expected capture to spill to disk")
	}
	if gotCap := capture.memBuf.Cap(); gotCap != 0 {
		t.Fatalf("memBuf.Cap() after disk spill = %d, want 0 so backing slice is reclaimable", gotCap)
	}

	gotBytes, marker, errBytes := capture.Bytes()
	if errBytes != nil {
		t.Fatalf("capture.Bytes: %v", errBytes)
	}
	if marker != "" {
		t.Fatalf("unexpected status marker: %q", marker)
	}
	if !bytes.Equal(gotBytes, payload) {
		t.Fatalf("captured bytes mismatch: len=%d want=%d", len(gotBytes), len(payload))
	}

	capture.Cleanup()
	if gotCap := capture.memBuf.Cap(); gotCap != 0 {
		t.Fatalf("memBuf.Cap() after Cleanup = %d, want 0", gotCap)
	}
}

func TestDeferredRequestBodyCaptureKeepsAnOrdinaryLargeRequestOffTheDisk(t *testing.T) {
	logsDir := t.TempDir()
	payload := bytes.Repeat([]byte("Z"), 4<<20)
	req, errReq := http.NewRequest(http.MethodPost, "http://example.com/v1/responses", io.NopCloser(bytes.NewReader(payload)))
	if errReq != nil {
		t.Fatalf("NewRequest: %v", errReq)
	}
	req.ContentLength = int64(len(payload))
	capture := attachDeferredRequestBodyCapture(req, logging.NewFileRequestLogger(false, logsDir, "", 10), &RequestInfo{}, false, false)
	defer capture.Cleanup()
	if _, errRead := io.Copy(io.Discard, req.Body); errRead != nil {
		t.Fatal(errRead)
	}
	entries, errDir := os.ReadDir(logsDir)
	if errDir != nil || len(entries) != 0 {
		t.Fatalf("temp files = %v, error = %v; want none for a 4 MiB request", entries, errDir)
	}
	if got, _, errBytes := capture.Bytes(); errBytes != nil || !bytes.Equal(got, payload) {
		t.Fatalf("captured %d bytes, error %v", len(got), errBytes)
	}
}
