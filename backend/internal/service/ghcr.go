package service

import "context"

// GHCRTagClient lists published image tags from GitHub Container Registry.
type GHCRTagClient interface {
	ListVersionTags(ctx context.Context, image string) ([]string, error)
}
