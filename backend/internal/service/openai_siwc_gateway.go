package service

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func usesChatGPTCodexUpstream(account *Account) bool {
	return account != nil && account.UsesOpenAICodexProtocol() && !account.IsOpenAISIWC()
}

func openAIOAuthResponsesURL(account *Account) string {
	if account != nil && account.IsOpenAISIWC() {
		return openaiPlatformAPIURL
	}
	return chatgptCodexURL
}

// ApplyOpenAISIWCHeaders replaces ChatGPT/Codex identity headers with the
// public SIWC agent identity. Isolated session IDs are preserved.
func ApplyOpenAISIWCHeaders(headers http.Header) {
	if headers == nil {
		return
	}
	sessionID := headers.Get("session_id")
	if sessionID == "" {
		sessionID = headers.Get("session-id")
	}
	for key := range headers {
		lower := strings.ToLower(key)
		if strings.HasPrefix(lower, "x-codex-") || strings.HasPrefix(lower, "x-oai-") || strings.HasPrefix(lower, "x-openai-attach-") {
			delete(headers, key)
		}
	}
	for _, name := range []string{"originator", "version", "chatgpt-account-id", "x-openai-fedramp", "conversation_id", "session-id", "thread-id", "x-openai-expected-account-id", "x-openai-subagent"} {
		deleteOpenAIHeaderEqualFold(headers, name)
	}
	headers.Set("User-Agent", fmt.Sprintf("%s (%s; %s)", openai.SIWCAgentNameHint, runtime.GOOS, runtime.GOARCH))
	if sessionID != "" {
		headers.Set("session_id", sessionID)
		headers.Set("X-Client-Request-Id", sessionID)
	}
}

// Both streaming and collected non-streaming SIWC requests use upstream SSE.
// Native WebSockets and compact have separate envelope fields.
func normalizeOpenAISIWCBody(body []byte, compact, websocket bool) ([]byte, error) {
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return nil, fmt.Errorf("invalid SIWC request body")
	}
	normalized := body
	var err error
	for _, key := range []string{"prompt_cache_retention", "prompt_cache_options", "max_completion_tokens", "temperature"} {
		normalized, err = sjson.DeleteBytes(normalized, key)
		if err != nil {
			return nil, err
		}
	}
	if instructions := gjson.GetBytes(normalized, "instructions"); instructions.Type == gjson.String && strings.TrimSpace(instructions.String()) == "" {
		normalized, err = sjson.DeleteBytes(normalized, "instructions")
		if err != nil {
			return nil, err
		}
	}
	input := gjson.GetBytes(normalized, "input")
	if input.IsArray() {
		items := make([]string, 0)
		changed, effort := false, ""
		input.ForEach(func(_, item gjson.Result) bool {
			if item.Get("type").String() == "configuration_update" {
				changed = true
				if value := item.Get("reasoning.effort"); value.Type == gjson.String && strings.TrimSpace(value.String()) != "" {
					effort = value.String()
				}
			} else {
				items = append(items, item.Raw)
			}
			return true
		})
		if changed {
			normalized = replaceOpenAIRawInput(normalized, input, items)
			if effort != "" {
				normalized, err = sjson.SetBytes(normalized, "reasoning.effort", effort)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	if compact || websocket {
		normalized, err = sjson.DeleteBytes(normalized, "stream")
	} else {
		normalized, err = sjson.SetBytes(normalized, "stream", true)
	}
	if err != nil {
		return nil, err
	}
	if compact {
		return sjson.DeleteBytes(normalized, "store")
	}
	if websocket {
		normalized, err = sjson.DeleteBytes(normalized, "background")
		if err != nil {
			return nil, err
		}
	}
	return sjson.SetBytes(normalized, "store", false)
}

func finalizeOpenAISIWCUpstreamRequest(req *http.Request, account *Account, compact bool) error {
	if req == nil || account == nil || !account.IsOpenAISIWC() {
		return nil
	}
	req.Host = ""
	ApplyOpenAISIWCHeaders(req.Header)
	if req.Method != http.MethodPost || req.Body == nil {
		return nil
	}
	body, err := readOpenAIUpstreamRequestBody(req)
	if err != nil {
		return err
	}
	if len(body) == 0 {
		return replaceOpenAIUpstreamRequestBody(req, body)
	}
	normalized, err := normalizeOpenAISIWCBody(body, compact || strings.HasSuffix(req.URL.Path, "/compact"), false)
	if err != nil {
		return err
	}
	return replaceOpenAIUpstreamRequestBody(req, normalized)
}

func readOpenAIUpstreamRequestBody(req *http.Request) ([]byte, error) {
	if req.GetBody != nil {
		reader, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		defer func() { _ = reader.Close() }()
		return io.ReadAll(reader)
	}
	if req.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	return body, err
}

func replaceOpenAIUpstreamRequestBody(req *http.Request, body []byte) error {
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	return nil
}

func PrepareOpenAISIWCProbe(req *http.Request, account *Account) error {
	if req == nil || account == nil || !account.IsOpenAISIWC() {
		return nil
	}
	return finalizeOpenAISIWCUpstreamRequest(req, account, strings.HasSuffix(req.URL.Path, "/compact"))
}

func normalizeOpenAISIWCWSPayload(payload map[string]any, account *Account) (map[string]any, error) {
	if account == nil || !account.IsOpenAISIWC() || payload == nil {
		return payload, nil
	}
	raw := payloadAsJSONBytes(payload)
	normalized, err := normalizeOpenAISIWCBody(raw, false, true)
	if err != nil {
		return nil, err
	}
	var decoded map[string]any
	if err := decodeOpenAIJSONUseNumber(normalized, &decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

func normalizeOpenAISIWCWSPayloadBytes(payload []byte, account *Account) ([]byte, error) {
	if account == nil || !account.IsOpenAISIWC() {
		return payload, nil
	}
	return normalizeOpenAISIWCBody(payload, false, true)
}

func siwcAgentUserAgent() string {
	return fmt.Sprintf("%s (%s; %s)", openai.SIWCAgentNameHint, runtime.GOOS, runtime.GOARCH)
}
