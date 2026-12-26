//go:build unit

package repository

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGHCRTagClientListVersionTagsFiltersAndPaginates(t *testing.T) {
	var sawAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			require.Equal(t, "repository:nidetuzi/sub2api:pull", r.URL.Query().Get("scope"))
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "anon-token"})
		case r.URL.Path == "/v2/nidetuzi/sub2api/tags/list" && r.URL.Query().Get("last") == "":
			require.Equal(t, "Bearer anon-token", r.Header.Get("Authorization"))
			sawAuth = true
			w.Header().Set("Link", `</v2/nidetuzi/sub2api/tags/list?last=0.2.31&n=100>; rel="next"`)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "nidetuzi/sub2api",
				"tags": []string{"latest", "0.2", "0.2.32", "0.2.32-amd64"},
			})
		case r.URL.Path == "/v2/nidetuzi/sub2api/tags/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "nidetuzi/sub2api",
				"tags": []string{"0.2.31", "0.2.30-arm64"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := &ghcrTagClient{
		httpClient: srv.Client(),
		registry:   srv.URL,
		tokenURL:   srv.URL + "/token",
	}

	tags, err := client.ListVersionTags(context.Background(), "ghcr.io/nidetuzi/sub2api")
	require.NoError(t, err)
	require.True(t, sawAuth)
	require.Equal(t, []string{"0.2.32", "0.2.31"}, tags)
}

func TestGHCRRepositoryPathRejectsDockerHub(t *testing.T) {
	_, err := ghcrRepositoryPath("weishaw/sub2api")
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "invalid GHCR image") || strings.Contains(err.Error(), "unsupported registry host"))
}
