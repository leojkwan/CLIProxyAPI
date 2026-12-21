package handlers

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
)

func gzipBody(t *testing.T, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, errWrite := w.Write(plain); errWrite != nil {
		t.Fatalf("gzip write: %v", errWrite)
	}
	if errClose := w.Close(); errClose != nil {
		t.Fatalf("gzip close: %v", errClose)
	}
	return buf.Bytes()
}

func zstdBody(t *testing.T, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, errNew := zstd.NewWriter(&buf)
	if errNew != nil {
		t.Fatalf("zstd writer: %v", errNew)
	}
	if _, errWrite := w.Write(plain); errWrite != nil {
		t.Fatalf("zstd write: %v", errWrite)
	}
	if errClose := w.Close(); errClose != nil {
		t.Fatalf("zstd close: %v", errClose)
	}
	return buf.Bytes()
}

func newBodyRequest(t *testing.T, body []byte, encoding string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	req := httptest.NewRequest(http.MethodPost, "/v1/test", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if encoding != "" {
		req.Header.Set("Content-Encoding", encoding)
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	return c, rec
}

func TestReadRequestBodyDecodesSupportedEncodings(t *testing.T) {
	plain := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)

	for _, tc := range []struct {
		name     string
		encoding string
		body     []byte
	}{
		{name: "plain", encoding: "", body: plain},
		{name: "identity", encoding: "identity", body: plain},
		{name: "zstd", encoding: "zstd", body: zstdBody(t, plain)},
		{name: "gzip", encoding: "gzip", body: gzipBody(t, plain)},
		{name: "x-gzip", encoding: "x-gzip", body: gzipBody(t, plain)},
		{name: "gzip_upper", encoding: "GZIP", body: gzipBody(t, plain)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newBodyRequest(t, tc.body, tc.encoding)
			decoded, err := ReadRequestBody(c)
			if err != nil {
				t.Fatalf("ReadRequestBody: %v", err)
			}
			if !bytes.Equal(decoded, plain) {
				t.Fatalf("decoded = %q, want %q", decoded, plain)
			}
		})
	}
}

func TestReadRequestBodyGzipOverCap(t *testing.T) {
	plain := bytes.Repeat([]byte("a"), 1024)
	c, _ := newBodyRequest(t, gzipBody(t, plain), "gzip")
	c.Set(MaxRequestBodyBytesContextKey, int64(64))

	if _, err := ReadRequestBody(c); err == nil {
		t.Fatalf("expected max bytes error for oversized gzip body")
	} else {
		var maxErr *http.MaxBytesError
		if !asMaxBytesErr(err, &maxErr) {
			t.Fatalf("error = %v (%T), want *http.MaxBytesError", err, err)
		}
	}
}

func TestReadRequestBodyMalformedGzip(t *testing.T) {
	// A gzip-looking body that is not valid JSON and cannot be gunzipped must fail
	// rather than fall through as compressed bytes.
	c, _ := newBodyRequest(t, []byte{0x1f, 0x8b, 0x08, 0x00, 0xde, 0xad}, "gzip")
	if _, err := ReadRequestBody(c); err == nil {
		t.Fatalf("expected decode error for malformed gzip body")
	}
}

// The crafted two-block frame from GHSA-fpmh-frq8-7rj8 panicked inside the zstd
// stream decoder goroutine, where gin recovery cannot reach it, and ended the
// process. It must fail as an ordinary decode error.
func TestReadRequestBodyCraftedZstd(t *testing.T) {
	frame := slices.Concat(
		[]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x38, 0x74, 0x06, 0x00, 0x42, 0xb8, 0x32, 0x0d, 0x1a, 0x00, 0x00, 0x00, 0x90, 0xaf, 0xfa, 0xff, 0x03, 0x00, 0x80, 0xff, 0x7f},
		bytes.Repeat([]byte{0xa5, 0x94, 0x52, 0x4a, 0x29}, 37),
		[]byte{0xa5, 0x94, 0x12, 0x00, 0xad, 0x56, 0x03, 0xee, 0xff, 0xdf, 0xb3, 0x1a, 0x1c, 0x1a, 0x00, 0xe0, 0xff, 0x1f, 0x0f, 0xb1, 0x9c, 0x5a, 0xcf, 0x4d, 0xe4, 0x1d, 0x7b, 0xab, 0x99, 0x5e, 0x01, 0x51, 0xa4, 0x73, 0xd8, 0xb1, 0xf3, 0x39, 0x4b, 0x67, 0xf6, 0xab, 0x1a, 0xab, 0x1a, 0xab, 0x1a},
		bytes.Repeat([]byte{0x8c, 0x31, 0xc6, 0x18, 0x63}, 1365),
		[]byte{0x8c, 0x31},
		bytes.Repeat([]byte{0x63, 0x8c, 0x31, 0xc6, 0x18}, 1365),
		[]byte{0x63, 0x2c},
		bytes.Repeat([]byte{0x31, 0xc6, 0x18, 0x63, 0x8c}, 1365),
		[]byte{0x31, 0x46},
		bytes.Repeat([]byte{0x31, 0xc6, 0x18, 0x63, 0x8c}, 1365),
		[]byte{0x31, 0x06, 0x00},
	)

	c, _ := newBodyRequest(t, frame, "zstd")
	if _, errRead := ReadRequestBody(c); errRead == nil {
		t.Fatalf("expected decode error for crafted zstd body")
	}
}

func TestReadRawRequestBodyContentLengthHint(t *testing.T) {
	payload := bytes.Repeat([]byte("A"), 1500*1024)

	t.Run("exact content length single buffer", func(t *testing.T) {
		c, _ := newBodyRequest(t, payload, "")
		got, err := ReadRawRequestBody(c)
		if err != nil {
			t.Fatalf("ReadRawRequestBody: %v", err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("got %d bytes, want %d bytes", len(got), len(payload))
		}

		res := testing.Benchmark(func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				got, errRead := readAllWithContentLengthHint(bytes.NewReader(payload), int64(len(payload)), 0)
				if errRead != nil || len(got) != len(payload) {
					b.Fatalf("read failed: len=%d err=%v", len(got), errRead)
				}
			}
		})
		if res.AllocedBytesPerOp() > int64(len(payload))+64*1024 {
			t.Fatalf("readAllWithContentLengthHint allocated %d B/op for %d byte payload", res.AllocedBytesPerOp(), len(payload))
		}
	})

	t.Run("chunked unknown content length", func(t *testing.T) {
		c, _ := newBodyRequest(t, payload[:1024], "")
		c.Request.ContentLength = -1
		got, err := ReadRawRequestBody(c)
		if err != nil {
			t.Fatalf("ReadRawRequestBody: %v", err)
		}
		if !bytes.Equal(got, payload[:1024]) {
			t.Fatalf("got %d bytes, want 1024", len(got))
		}
	})

	t.Run("spoofed huge content length is capped safely", func(t *testing.T) {
		small := []byte("hello")
		got, err := readAllWithContentLengthHint(bytes.NewReader(small), 1<<40, 1024)
		if err != nil {
			t.Fatalf("readAllWithContentLengthHint: %v", err)
		}
		if !bytes.Equal(got, small) {
			t.Fatalf("got %q, want %q", got, small)
		}
	})

	t.Run("body larger than content length hint still reads completely", func(t *testing.T) {
		full := bytes.Repeat([]byte("x"), 4096)
		got, err := readAllWithContentLengthHint(bytes.NewReader(full), 128, 0)
		if err != nil {
			t.Fatalf("readAllWithContentLengthHint: %v", err)
		}
		if !bytes.Equal(got, full) {
			t.Fatalf("got %d bytes, want %d", len(got), len(full))
		}
	})

	t.Run("nil body matches GetRawData error", func(t *testing.T) {
		c, _ := newBodyRequest(t, nil, "")
		c.Request.Body = nil
		if _, err := ReadRawRequestBody(c); err == nil {
			t.Fatal("expected error for nil request body")
		}
	})
}

func asMaxBytesErr(err error, target **http.MaxBytesError) bool {
	for err != nil {
		if mbe, ok := err.(*http.MaxBytesError); ok {
			*target = mbe
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
