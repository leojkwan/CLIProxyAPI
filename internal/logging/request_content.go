package logging

import (
	"encoding/json"
	"strconv"
)

// maxSummaryValueBytes bounds a routing value that may stay in an error log.
const maxSummaryValueBytes = 96

type summarizedRequest struct {
	Model       json.RawMessage `json:"model"`
	ServiceTier json.RawMessage `json:"service_tier"`
	Stream      json.RawMessage `json:"stream"`
	Reasoning   json.RawMessage `json:"reasoning"`
}

type requestContentSummary struct {
	Model           string `json:"model,omitempty"`
	ServiceTier     string `json:"service_tier,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	Stream          *bool  `json:"stream,omitempty"`
	ContentOmitted  bool   `json:"content_omitted"`
	Bytes           int    `json:"bytes"`
}

// SummarizeRequestContent replaces a request body in an error log. It keeps the model, a few
// routing fields and the size, and never any text of the request. The result is a JSON object,
// so a reader of the log still finds the model where the body was. An empty body stays empty.
func SummarizeRequestContent(body []byte) []byte {
	if len(body) == 0 {
		return nil
	}
	summary := requestContentSummary{ContentOmitted: true, Bytes: len(body)}
	var request summarizedRequest
	if errParse := json.Unmarshal(body, &request); errParse == nil {
		summary.Model = routingValue(request.Model)
		summary.ServiceTier = routingValue(request.ServiceTier)
		var stream bool
		if len(request.Stream) > 0 && json.Unmarshal(request.Stream, &stream) == nil {
			summary.Stream = &stream
		}
		var reasoning struct {
			Effort json.RawMessage `json:"effort"`
		}
		if len(request.Reasoning) > 0 && json.Unmarshal(request.Reasoning, &reasoning) == nil {
			summary.ReasoningEffort = routingValue(reasoning.Effort)
		}
	}
	out, errMarshal := json.Marshal(summary)
	if errMarshal != nil {
		return omittedRequestContent(len(body))
	}
	return out
}

// omittedRequestContent stands in for an upstream request body, which is not even read.
func omittedRequestContent(size int) []byte {
	return []byte(`{"content_omitted":true,"bytes":` + strconv.Itoa(size) + `}`)
}

// routingValue returns a short identifier such as a model name, and nothing for any other value.
func routingValue(raw json.RawMessage) string {
	var value string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil || len(value) > maxSummaryValueBytes {
		return ""
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.', r == ':', r == '/', r == '@', r == '(', r == ')', r == '[', r == ']':
		default:
			return ""
		}
	}
	return value
}
