package redis

import (
	"context"
	"fmt"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

const DedupTTL = 24 * time.Hour

type Deduplicator struct {
	client goredis.Cmdable
}

func NewDeduplicator(client goredis.Cmdable) *Deduplicator {
	return &Deduplicator{client: client}
}

func (d *Deduplicator) Claim(ctx context.Context, messageID string) (bool, error) {
	if messageID == "" {
		return false, fmt.Errorf("message ID cannot be empty")
	}
	claimed, err := d.client.SetNX(ctx, "wa:dedup:"+messageID, "1", DedupTTL).Result()
	if err != nil {
		return false, fmt.Errorf("claim message ID: %w", err)
	}
	return claimed, nil
}

func (d *Deduplicator) Forget(ctx context.Context, messageID string) error {
	if messageID == "" {
		return fmt.Errorf("message ID cannot be empty")
	}
	if err := d.client.Del(ctx, "wa:dedup:"+messageID).Err(); err != nil {
		return fmt.Errorf("release message ID claim: %w", err)
	}
	return nil
}
