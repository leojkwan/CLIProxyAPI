package helps

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/MoeForge/moego/ojson"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// CodexSSEClientError preserves the event's retry hint after the proxy has
// decided to deliver the error in-stream. Codex reads nested headers first.
func CodexSSEClientError(format sdktranslator.Format, event []byte, message string) string {
	if format != sdktranslator.FormatOpenAIResponse && format != sdktranslator.FormatCodex {
		return message
	}
	code := ojson.Get(message, "error.code").String()
	if code != "server_is_overloaded" && code != "policy_capacity_unavailable" {
		return message
	}

	key, nested := codexSSERetryAfter(ojson.Get(message, "error.headers"))
	if nested != "" {
		return message
	}
	_, fallback := codexSSERetryAfter(ojson.GetBytesNoCopy(event, "headers"))
	if fallback == "" && key == "" {
		return message
	}
	doc := ojson.NewDocString(message)
	if fallback == "" {
		_ = doc.Delete("error.headers." + key)
	} else {
		if key == "" {
			key = "Retry-After"
		}
		_ = doc.Set("error.headers."+key, fallback)
	}
	return doc.String()
}

func codexSSERetryAfter(headers ojson.Result) (key, value string) {
	headers.ForEach(func(name, raw ojson.Result) bool {
		if !strings.EqualFold(name.String(), "Retry-After") {
			return true
		}
		key = name.String()
		text := strings.TrimSpace(raw.String())
		if _, err := strconv.ParseUint(text, 10, 64); err == nil {
			value = text
		} else if _, errDate := http.ParseTime(text); errDate == nil {
			value = text
		}
		return value == ""
	})
	return key, value
}
