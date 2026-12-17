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
	if !ojson.Valid(message) {
		return message
	}
	code := strings.ToLower(strings.TrimSpace(ojson.Get(message, "error.code").String()))
	if code != "server_is_overloaded" && code != "policy_capacity_unavailable" {
		return message
	}

	nestedHeaders := ojson.Get(message, "error.headers")
	matchedKeys, validKey, nested, needsNormalize := inspectCodexSSERetryAfter(nestedHeaders)
	if nested != "" && len(matchedKeys) == 1 && !needsNormalize {
		return message
	}

	value := nested
	targetKey := validKey
	if value == "" && len(event) > 0 && ojson.ValidBytes(event) {
		for _, path := range []string{"headers", "body.headers"} {
			_, _, candidate, _ := inspectCodexSSERetryAfter(ojson.GetBytesNoCopy(event, path))
			if candidate != "" {
				value = candidate
				break
			}
		}
	}
	if value == "" && len(matchedKeys) == 0 {
		return message
	}

	doc := ojson.NewDocString(message)
	if nestedHeaders.Exists() && !nestedHeaders.IsObject() {
		if value == "" {
			return message
		}
		_ = doc.SetRaw("error.headers", "{}")
	} else {
		for _, k := range matchedKeys {
			_ = doc.Delete("error.headers." + k)
		}
	}
	if value != "" {
		if targetKey == "" {
			if len(matchedKeys) > 0 {
				targetKey = matchedKeys[0]
			} else {
				targetKey = "Retry-After"
			}
		}
		_ = doc.Set("error.headers."+targetKey, value)
	}
	return doc.String()
}

func inspectCodexSSERetryAfter(headers ojson.Result) (matchedKeys []string, validKey, validValue string, needsNormalize bool) {
	if !headers.IsObject() {
		return nil, "", "", false
	}
	headers.ForEach(func(name, raw ojson.Result) bool {
		key := name.String()
		if !strings.EqualFold(key, "Retry-After") {
			return true
		}
		matchedKeys = append(matchedKeys, key)
		if validValue != "" {
			return true
		}
		if raw.Type != ojson.String && raw.Type != ojson.Number {
			return true
		}
		text := strings.TrimSpace(raw.String())
		if isValidCodexRetryAfterValue(text) {
			validKey = key
			validValue = text
			needsNormalize = raw.Type != ojson.String || raw.String() != text
		}
		return true
	})
	return matchedKeys, validKey, validValue, needsNormalize
}

func isValidCodexRetryAfterValue(text string) bool {
	if text == "" {
		return false
	}
	if _, err := strconv.ParseUint(text, 10, 64); err == nil {
		return true
	}
	_, errDate := http.ParseTime(text)
	return errDate == nil
}
