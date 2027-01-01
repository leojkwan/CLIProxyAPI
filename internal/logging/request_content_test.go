package logging

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func TestSummarizeRequestContentKeepsOnlyRoutingFields(t *testing.T) {
	body := []byte(`{"model":"gpt-6-codex","instructions":"SECRET-A","input":[{"content":"SECRET-B"}],"stream":true,"service_tier":"default","reasoning":{"effort":"high","summary":"SECRET-C"},"metadata":{"user_id":"SECRET-D"}}`)
	got := SummarizeRequestContent(body)
	if bytes.Contains(got, []byte("SECRET")) {
		t.Fatalf("summary leaks request content: %s", got)
	}
	var fields map[string]any
	if err := json.Unmarshal(got, &fields); err != nil {
		t.Fatalf("summary is not JSON: %v: %s", err, got)
	}
	want := map[string]any{"model": "gpt-6-codex", "stream": true, "service_tier": "default", "reasoning_effort": "high", "content_omitted": true, "bytes": float64(len(body))}
	if len(fields) != len(want) {
		t.Fatalf("fields = %v, want %v", fields, want)
	}
	for key, value := range want {
		if fields[key] != value {
			t.Errorf("%s = %v, want %v", key, fields[key], value)
		}
	}
}

func TestSummarizeRequestContentOnUnusualBodies(t *testing.T) {
	for name, body := range map[string]string{
		"not json":          "SECRET plain text",
		"cut off":           `{"model":"m","input":"SECRET`,
		"text as model":     `{"model":"SECRET words with spaces"}`,
		"long model":        `{"model":"` + strings.Repeat("SECRET", 40) + `"}`,
		"object as model":   `{"model":{"x":"SECRET"},"stream":"SECRET","reasoning":"SECRET"}`,
		"array":             `["SECRET"]`,
		"tier with content": `{"service_tier":"SECRET\nline"}`,
	} {
		t.Run(name, func(t *testing.T) {
			got := SummarizeRequestContent([]byte(body))
			if bytes.Contains(got, []byte("SECRET")) {
				t.Fatalf("summary leaks request content: %s", got)
			}
			if !json.Valid(got) || !bytes.Contains(got, []byte(`"content_omitted":true`)) {
				t.Fatalf("unexpected summary: %s", got)
			}
		})
	}
	if got := SummarizeRequestContent(nil); got != nil {
		t.Fatalf("empty body gives %q, want nothing", got)
	}
}

func TestDeferredAPICaptureOmitsRequestContent(t *testing.T) {
	render := func(omit bool, body string) (string, int) {
		capture := NewDeferredAPICapture()
		if omit {
			capture.OmitRequestContent()
		}
		var used int
		for _, record := range []func(){
			func() {
				_, used, _ = capture.RecordRequest([]byte(body), func(_ int, _ time.Time, captured []byte, _, _ bool) DeferredAPIRequest {
					return func() []byte { return captured }
				})
			},
			func() {
				_, used, _ = capture.RecordRequestRendererFromWriterTo(len(body), strings.NewReader(body), func(_ int, _ time.Time, captured []byte, _, _ bool) DeferredAPIRequestRenderer {
					return bytesRenderer(captured)
				})
			},
		} {
			record()
		}
		return string(capture.RenderAPIRequests()), used
	}
	body := `{"model":"m","input":"` + strings.Repeat("SECRET", 2000) + `"}`
	if got, _ := render(false, body); strings.Count(got, body) != 2 {
		t.Fatal("without the setting both bodies must stay complete")
	}
	got, used := render(true, body)
	if strings.Contains(got, "SECRET") || strings.Count(got, `"content_omitted":true`) != 2 {
		t.Fatalf("unexpected upstream sections: %.300s", got)
	}
	if used > 256 {
		t.Fatalf("holds %d bytes for omitted bodies", used)
	}
}

type bytesRenderer []byte

func (r bytesRenderer) Render() []byte { return r }

func (r bytesRenderer) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write(r)
	return int64(n), err
}
