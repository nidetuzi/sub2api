package repository

import (
	"context"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

type openAIOAuth429Store struct {
	rdb *redis.Client
}

// NewOpenAIOAuth429Store stores OpenAI OAuth 429 recovery state in Redis.
func NewOpenAIOAuth429Store(rdb *redis.Client) service.OpenAIOAuth429Store {
	if rdb == nil {
		return nil
	}
	return &openAIOAuth429Store{rdb: rdb}
}

func (s *openAIOAuth429Store) Save(ctx context.Context, key string, payload []byte, ttl time.Duration) error {
	return s.rdb.Set(ctx, key, payload, ttl).Err()
}

func (s *openAIOAuth429Store) Load(ctx context.Context, key string) ([]byte, error) {
	payload, err := s.rdb.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	return payload, err
}

func (s *openAIOAuth429Store) Delete(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	return s.rdb.Del(ctx, keys...).Err()
}

func (s *openAIOAuth429Store) Claim(ctx context.Context, key, holder string, ttl time.Duration) (bool, error) {
	return s.rdb.SetNX(ctx, key, holder, ttl).Result()
}
