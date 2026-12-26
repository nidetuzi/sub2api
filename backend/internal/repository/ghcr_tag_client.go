package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

var ghcrVersionTagPattern = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

type ghcrTagClient struct {
	httpClient *http.Client
	token      string
	registry   string
	tokenURL   string
}

type ghcrTagClientError struct {
	err error
}

type ghcrTokenResponse struct {
	Token string `json:"token"`
}

type ghcrTagsResponse struct {
	Name string   `json:"name"`
	Tags []string `json:"tags"`
}

// NewGHCRTagClient creates a GHCR tag listing client.
func NewGHCRTagClient(proxyURL string, allowDirectOnProxyError bool) service.GHCRTagClient {
	sharedClient, err := httpclient.GetClient(httpclient.Options{
		Timeout:  30 * time.Second,
		ProxyURL: proxyURL,
	})
	if err != nil {
		if strings.TrimSpace(proxyURL) != "" && !allowDirectOnProxyError {
			slog.Warn("proxy client init failed, all requests will fail", "service", "ghcr_tags", "error", err)
			return &ghcrTagClientError{err: fmt.Errorf("proxy client init failed and direct fallback is disabled; set security.proxy_fallback.allow_direct_on_error=true to allow fallback: %w", err)}
		}
		sharedClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &ghcrTagClient{
		httpClient: cloneHTTPClient(sharedClient),
		token:      strings.TrimSpace(os.Getenv("UPDATE_GITHUB_TOKEN")),
		registry:   "https://ghcr.io",
		tokenURL:   "https://ghcr.io/token",
	}
}

func (c *ghcrTagClientError) ListVersionTags(context.Context, string) ([]string, error) {
	return nil, c.err
}

func (c *ghcrTagClient) ListVersionTags(ctx context.Context, image string) ([]string, error) {
	repository, err := ghcrRepositoryPath(image)
	if err != nil {
		return nil, err
	}

	token, err := c.registryToken(ctx, repository)
	if err != nil {
		return nil, err
	}

	tags := make([]string, 0, 16)
	nextURL := c.registry + "/v2/" + repository + "/tags/list?n=100"
	for nextURL != "" {
		pageTags, link, err := c.fetchTagPage(ctx, nextURL, token)
		if err != nil {
			return nil, err
		}
		for _, tag := range pageTags {
			if ghcrVersionTagPattern.MatchString(tag) {
				tags = append(tags, tag)
			}
		}
		nextURL = link
	}
	return tags, nil
}

func (c *ghcrTagClient) registryToken(ctx context.Context, repository string) (string, error) {
	query := url.Values{}
	query.Set("service", "ghcr.io")
	query.Set("scope", "repository:"+repository+":pull")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.tokenURL+"?"+query.Encode(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Sub2API-Updater")
	if c.token != "" {
		req.SetBasicAuth("token", c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GHCR token request returned %d", resp.StatusCode)
	}

	var payload ghcrTokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", err
	}
	if strings.TrimSpace(payload.Token) == "" {
		return "", fmt.Errorf("GHCR token response missing token")
	}
	return payload.Token, nil
}

func (c *ghcrTagClient) fetchTagPage(ctx context.Context, pageURL, token string) ([]string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "Sub2API-Updater")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, "", fmt.Errorf("GHCR tags request returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var payload ghcrTagsResponse
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, "", err
	}
	return payload.Tags, nextGHCRPageURL(c.registry, resp.Header.Get("Link")), nil
}

func ghcrRepositoryPath(image string) (string, error) {
	image = strings.TrimSpace(image)
	image = strings.TrimPrefix(image, "https://")
	image = strings.TrimPrefix(image, "http://")
	host, repo, ok := strings.Cut(image, "/")
	if !ok || host == "" || repo == "" {
		return "", fmt.Errorf("invalid GHCR image %q", image)
	}
	if !strings.EqualFold(host, "ghcr.io") {
		return "", fmt.Errorf("unsupported registry host %q", host)
	}
	if name, _, found := strings.Cut(repo, ":"); found {
		repo = name
	}
	if strings.Count(repo, "/") != 1 {
		return "", fmt.Errorf("invalid GHCR repository %q", repo)
	}
	return repo, nil
}

func nextGHCRPageURL(registry, linkHeader string) string {
	for _, part := range strings.Split(linkHeader, ",") {
		part = strings.TrimSpace(part)
		if !strings.Contains(part, `rel="next"`) && !strings.Contains(part, "rel=next") {
			continue
		}
		start := strings.Index(part, "<")
		end := strings.Index(part, ">")
		if start < 0 || end <= start+1 {
			continue
		}
		next := part[start+1 : end]
		if strings.HasPrefix(next, "http://") || strings.HasPrefix(next, "https://") {
			return next
		}
		if strings.HasPrefix(next, "/") {
			return strings.TrimRight(registry, "/") + next
		}
	}
	return ""
}
