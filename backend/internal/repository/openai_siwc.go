package repository

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
)

func (s *openaiOAuthService) ExchangeSIWCCode(ctx context.Context, code, codeVerifier, redirectURI, proxyURL, clientID string) (*openai.TokenResponse, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"code":          {code},
		"code_verifier": {codeVerifier},
		"redirect_uri":  {redirectURI},
		"resource":      {openai.SIWCResource},
	}
	return s.requestSIWCToken(ctx, form, proxyURL, true)
}

func (s *openaiOAuthService) RefreshSIWCToken(ctx context.Context, refreshToken, proxyURL, clientID string) (*openai.TokenResponse, error) {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {clientID},
		"refresh_token": {refreshToken},
		"resource":      {openai.SIWCResource},
	}
	return s.requestSIWCToken(ctx, form, proxyURL, false)
}

func (s *openaiOAuthService) requestSIWCToken(ctx context.Context, form url.Values, proxyURL string, requireIDToken bool) (*openai.TokenResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	clientID := strings.TrimSpace(form.Get("client_id"))
	if clientID == "" || clientID == openai.SIWCDynamicClientID {
		return nil, infraerrors.New(http.StatusBadRequest, "OPENAI_SIWC_CLIENT_ID_REQUIRED", "SIWC requires the issued client_id")
	}
	client, err := createOpenAIReqClient(proxyURL)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_OAUTH_CLIENT_INIT_FAILED", "create OpenAI OAuth HTTP client failed")
	}
	endpoint := s.siwcTokenURL
	if endpoint == "" {
		endpoint = openai.SIWCTokenURL
	}
	var token openai.TokenResponse
	resp, err := client.R().
		SetContext(ctx).
		SetHeader("User-Agent", openai.SIWCAgentNameHint).
		SetHeader("Accept", "application/json").
		SetFormDataFromValues(form).
		SetSuccessResult(&token).
		Post(endpoint)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if shouldReturnOpenAINoProxyHint(ctx, proxyURL, err) {
			return nil, newOpenAINoProxyHintError(err)
		}
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_OAUTH_REQUEST_FAILED", "SIWC token request failed")
	}
	if !resp.IsSuccessState() {
		return nil, siwcTokenRequestError(resp.StatusCode, resp.Bytes())
	}
	if err := openai.ValidateSIWCTokenResponse(&token, requireIDToken); err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_SIWC_GRANT_INVALID", err.Error())
	}
	return &token, nil
}

func siwcTokenRequestError(status int, body []byte) error {
	code := siwcTokenErrorCode(body)
	message := "SIWC token request failed"
	if code != "" {
		message += ": " + code
	} else if status > 0 {
		message += ": status " + strconv.Itoa(status)
	}
	return infraerrors.New(http.StatusBadGateway, "OPENAI_SIWC_TOKEN_FAILED", message)
}

func siwcTokenErrorCode(body []byte) string {
	var parsed struct {
		Error any `json:"error"`
	}
	if json.Unmarshal(body, &parsed) != nil || parsed.Error == nil {
		return ""
	}
	switch value := parsed.Error.(type) {
	case string:
		return strings.TrimSpace(value)
	case map[string]any:
		if code, ok := value["code"].(string); ok {
			return strings.TrimSpace(code)
		}
	}
	return ""
}
