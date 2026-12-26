package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSIWCGatewayHTTPPassthroughAndWebSocket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	account := &Account{ID: 981, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "siwc-at", "auth_mode": "siwc", "chatgpt_account_id": "acct-siwc"}}
	for _, stream := range []bool{false, true} {
		for _, passthrough := range []bool{false, true} {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("originator", "codex_cli_rs")
			c.Request.Header.Set("x-codex-turn-state", "must-not-leak")
			body := []byte(`{"model":"gpt-6-sol","input":[{"role":"user","content":"hello","integer":9007199254740993}],"temperature":0.7,"store":true,"stream":false}`)
			var req *http.Request
			var err error
			if passthrough {
				req, err = svc.buildUpstreamRequestOpenAIPassthrough(context.Background(), c, account, body, "siwc-at")
			} else {
				req, err = svc.buildUpstreamRequest(context.Background(), c, account, body, "siwc-at", stream, "isolated-key", false)
			}
			require.NoError(t, err)
			require.Equal(t, "https://api.openai.com/v1/responses", req.URL.String())
			require.Equal(t, "Bearer siwc-at", req.Header.Get("Authorization"))
			require.Empty(t, req.Header.Get("Content-Encoding"))
			require.Empty(t, req.Header.Get("chatgpt-account-id"))
			require.Empty(t, req.Header.Get("originator"))
			require.Empty(t, req.Header.Get("x-codex-turn-state"))
			require.Contains(t, req.Header.Get("User-Agent"), "Sub2API")
			wireBody, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.True(t, gjson.GetBytes(wireBody, "stream").Bool())
			require.False(t, gjson.GetBytes(wireBody, "store").Bool())
			require.False(t, gjson.GetBytes(wireBody, "temperature").Exists())
			require.Equal(t, "9007199254740993", gjson.GetBytes(wireBody, "input.0.integer").Raw)
		}
	}
	wsURL, err := svc.buildOpenAIResponsesWSURL(account)
	require.NoError(t, err)
	require.Equal(t, "wss://api.openai.com/v1/responses", wsURL)
	wsBody := []byte(`{"type":"response.create","model":"gpt-6-sol","stream":true,"background":true,"input":[{"type":"configuration_update","reasoning":{"effort":"high"}},{"role":"user","content":"hi"}]}`)
	normalized, err := normalizeOpenAISIWCWSPayloadBytes(wsBody, account)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(normalized, "stream").Exists())
	require.False(t, gjson.GetBytes(normalized, "background").Exists())
	require.Equal(t, "high", gjson.GetBytes(normalized, "reasoning.effort").String())
	require.Equal(t, int64(1), gjson.GetBytes(normalized, "input.#").Int())
	headers := http.Header{"Originator": {"codex_cli_rs"}, "Chatgpt-Account-Id": {"acct"}, "Session-Id": {"isolated"}, "Openai-Beta": {"responses_websockets=2026-02-06"}}
	ApplyOpenAISIWCHeaders(headers)
	require.Empty(t, headers.Get("Originator"))
	require.Empty(t, headers.Get("Chatgpt-Account-Id"))
	require.Equal(t, "isolated", headers.Get("session_id"))

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	wsHeaders, _, err := svc.buildOpenAIWSHeaders(context.Background(), c, account, "siwc-at", OpenAIWSProtocolDecision{}, false, "", "", "isolated-key", "gpt-6-sol", "priority")
	require.NoError(t, err)
	require.Empty(t, wsHeaders.Get("x-codex-routing-hint"))
	require.Empty(t, wsHeaders.Get("originator"))
	require.Contains(t, wsHeaders.Get("User-Agent"), "Sub2API")
}

func TestSIWCCompactBodyAndLegacyAccountIsolation(t *testing.T) {
	body := []byte(`{"model":"gpt-6-sol","stream":true,"store":true,"input":"hi"}`)
	normalized, err := normalizeOpenAISIWCBody(body, true, false)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(normalized, "stream").Exists())
	require.False(t, gjson.GetBytes(normalized, "store").Exists())
	legacy := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	require.False(t, legacy.IsOpenAISIWC())
	require.Equal(t, chatgptCodexURL, openAIOAuthResponsesURL(legacy))
}
