package auth

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

type Limiter struct {
	rdb *redis.Client
}

func NewLimiter(rdb *redis.Client) *Limiter {
	return &Limiter{rdb: rdb}
}

func (l *Limiter) Hit(ctx context.Context, key string, max int, window time.Duration) error {
	l.rdb.SetNX(ctx, key, 0, window) // создаёт ключ с TTL, если его ещё нет
	n, err := l.rdb.Incr(ctx, key).Result()
	if err != nil {
		return err
	}
	if n > int64(max) {
		return ErrTooManyAttempts
	}
	return nil
}

func (l *Limiter) Reset(ctx context.Context, key string) {
	l.rdb.Del(ctx, key)
}
