package redis

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

func NewClient(ctx context.Context, address string) (*goredis.Client, error) {
	options, err := goredis.ParseURL(address)
	if err != nil {
		return nil, fmt.Errorf("parse REDIS_URL: %w", err)
	}
	options.DialTimeout = 5 * time.Second
	options.ReadTimeout = 3 * time.Second
	options.WriteTimeout = 3 * time.Second
	client := goredis.NewClient(options)
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("connect to Redis: %w", err)
	}
	return client, nil
}

func ParseURL(raw string) (*goredis.Options, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("empty Redis URL")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	options, err := goredis.ParseURL(parsed.String())
	if err != nil {
		return nil, fmt.Errorf("parse Redis URL: %w", err)
	}
	return options, nil
}
