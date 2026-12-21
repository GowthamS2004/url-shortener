package internal

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

type Store struct {
	db    *pgxpool.Pool
	cache *redis.Client
}

func New(ctx context.Context, pgConnString, redisAddr string) (*Store, error) {
	pool, err := pgxpool.New(ctx, pgConnString)
	if err != nil {
		return nil, fmt.Errorf("failed to create pg pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("failed to ping postgres: %w", err)
	}

	rdb := redis.NewClient(&redis.Options{
		Addr: redisAddr,
	})
	if err := rdb.Ping(ctx).Err(); err != nil {
		pool.Close()
		return nil, fmt.Errorf("failed to ping redis: %w", err)
	}
	s := &Store{
		db:    pool,
		cache: rdb,
	}

	if err := s.InitSchema(ctx); err != nil {
		s.Close()
		return nil, fmt.Errorf("failed to initialize schema: %w", err)
	}

	return s, nil
}

func (s *Store) Close() {
	s.db.Close()
	_ = s.cache.Close()
}

func (s *Store) Save(ctx context.Context, code, originalURL string) error {
	_, err := s.db.Exec(ctx,
		`INSERT INTO urls (code, original_url) VALUES ($1, $2)`,
		code, originalURL,
	)
	return err
}

func (s *Store) InitSchema(ctx context.Context) error {
	query := `
		CREATE TABLE IF NOT EXISTS urls (
			code VARCHAR(10) PRIMARY KEY,
			original_url TEXT NOT NULL,
			created_at TIMESTAMPTZ DEFAULT NOW(),
		    clicks BIGINT NOT NULL DEFAULT 0
		);
		ALTER TABLE urls ADD COLUMN IF NOT EXISTS clicks BIGINT NOT NULL DEFAULT 0;
	`
	_, err := s.db.Exec(ctx, query)
	return err
}

func (s *Store) Get(ctx context.Context, code string) (string, bool, error) {
	val, err := s.cache.Get(ctx, code).Result()
	if err == nil {
		fmt.Println("CACHE HIT:", code)
		return val, true, nil
	}
	if !errors.Is(err, redis.Nil) {
		fmt.Println("redis get error:", err)
	}
	fmt.Println("CACHE MISS -> DB:", code)
	var originalURL string
	err = s.db.QueryRow(ctx,
		`SELECT original_url from urls WHERE code = $1`,
		code,
	).Scan(&originalURL)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}

	if err = s.cache.Set(ctx, code, originalURL, 30*time.Second).Err(); err != nil {
		fmt.Println("redis set error: ", err)
	}

	return originalURL, true, nil
}

var rateLimitScript = redis.NewScript(`
local current = redis.call("INCR", KEYS[1])
if current == 1 then
    redis.call("EXPIRE", KEYS[1], ARGV[1])
end
return current
`)

func (s *Store) AllowRequest(ctx context.Context, ip string, limit int64, window time.Duration) (bool, error) {
	key := "rate:" + ip

	count, err := rateLimitScript.Run(ctx, s.cache, []string{key}, int(window.Seconds())).Int64()
	if err != nil {
		return false, err
	}

	return count <= limit, nil
}

func (s *Store) IncrementClicks(ctx context.Context, code string) error {
	return s.cache.Incr(ctx, "clicks:"+code).Err()
}

func (s *Store) GetClicks(ctx context.Context, code string) (int64, error) {
	// 1. Persisted clicks from PostgreSQL
	var dbClicks int64
	if err := s.db.QueryRow(ctx, `SELECT clicks FROM urls WHERE code = $1`, code).Scan(&dbClicks); err != nil {
		return 0, err
	}

	// 2. Pending (unflushed) clicks in Redis
	redisClicks, err := s.cache.Get(ctx, "clicks:"+code).Int64()
	if err != nil && !errors.Is(err, redis.Nil) {
		// Fall back to Postgres count if Redis is down
		return dbClicks, nil
	}

	return dbClicks + redisClicks, nil
}

func (s *Store) FlushClicks(ctx context.Context) error{
	keys, err := s.cache.Keys(ctx, "clicks:*").Result()
	if err != nil{
		return err
	}

	for _, key := range keys{
		val, err := s.cache.GetDel(ctx, key).Int64()
		if err != nil || val == 0{
			continue
		}

		code := key[len("clicks:"):]
		if _, err := s.db.Exec(ctx,
			`UPDATE urls SET clicks = clicks + $1 WHERE code = $2`,
			val, code,
		); err != nil{
			s.cache.IncrBy(ctx, key, val)
			return err
		}
	}
	return nil
}