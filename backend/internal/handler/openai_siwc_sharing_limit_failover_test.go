//go:build unit

package handler

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func siwcSharingLimitAccounts(count int) []service.Account {
	accounts := preContentAccounts(count)
	for i := range accounts {
		accounts[i].Name = "openai-siwc"
		accounts[i].Type = service.AccountTypeOAuth
		accounts[i].Credentials = map[string]any{
			"access_token":       "siwc-token",
			"auth_mode":          service.OpenAIAuthModeSIWC,
			"chatgpt_account_id": "siwc-account",
			"base_url":           "http://upstream.example",
		}
	}
	return accounts
}

func TestOpenAISIWCSharingLimitSwitchesAccount(t *testing.T) {
	const sharingLimit = `{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"The ChatGPT user has reached their Subscription Sharing usage limit.","type":"invalid_request_error"}}`
	rec, upstream := serveMessagesScenario(t, preContentFailoverScenario{
		accounts:    siwcSharingLimitAccounts(2),
		requestBody: `{"model":"gpt-5.4","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":false}`,
		respond: func(call int) (*http.Response, error) {
			if call == 1 {
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(sharingLimit)),
				}, nil
			}
			return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerSuccess))), nil
		},
	})

	require.Equal(t, []int64{9201, 9202}, upstream.hits, "body: %q", rec.Body.String())
	require.Equal(t, http.StatusOK, rec.Code, "body: %q", rec.Body.String())
}

func TestOpenAISIWCSharingLimitExhaustedReturns429(t *testing.T) {
	const sharingLimit = `{"code":"subscription_sharing_usage_limit_exceeded","message":"The ChatGPT user has reached their Subscription Sharing usage limit.","type":"invalid_request_error"}`
	rec, upstream := serveMessagesScenario(t, preContentFailoverScenario{
		accounts:    siwcSharingLimitAccounts(1),
		maxSwitches: 1,
		requestBody: `{"model":"gpt-5.4","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":false}`,
		respond: func(call int) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(sharingLimit)),
			}, nil
		},
	})

	require.Equal(t, []int64{9201}, upstream.hits, "body: %q", rec.Body.String())
	require.Equal(t, http.StatusTooManyRequests, rec.Code, "body: %q", rec.Body.String())
	require.Contains(t, rec.Body.String(), "rate_limit_error")
}

func TestOpenAICodexSharingLimitBodyDoesNotSwitchOn400(t *testing.T) {
	const sharingLimit = `{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"The ChatGPT user has reached their Subscription Sharing usage limit.","type":"invalid_request_error"}}`
	accounts := usageLimitOAuthAccounts(2)
	rec, upstream := serveMessagesScenario(t, preContentFailoverScenario{
		accounts:    accounts,
		requestBody: `{"model":"gpt-5.4","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":false}`,
		respond: func(call int) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(sharingLimit)),
			}, nil
		},
	})

	require.Equal(t, []int64{9201}, upstream.hits, "body: %q", rec.Body.String())
	require.NotEqual(t, http.StatusOK, rec.Code, "body: %q", rec.Body.String())
}
