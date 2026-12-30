package service

import (
	"crypto/sha256"

	"github.com/gin-gonic/gin"
)

const gpt6SamplingCacheKey = "openai_gpt6_sampling_cache"

type gpt6SamplingCache struct {
	model string
	sum   [32]byte
}

func rememberGPT6Sampling(c *gin.Context, body []byte, model string) {
	if c == nil {
		return
	}
	c.Set(gpt6SamplingCacheKey, gpt6SamplingCache{model: model, sum: sha256.Sum256(body)})
}

func gpt6SamplingAlreadyDone(c *gin.Context, body []byte, model string) bool {
	if c == nil {
		return false
	}
	value, ok := c.Get(gpt6SamplingCacheKey)
	if !ok {
		return false
	}
	cached, ok := value.(gpt6SamplingCache)
	if !ok || cached.model != model {
		return false
	}
	return cached.sum == sha256.Sum256(body)
}
