# URL Shortener (Go + PostgreSQL + Redis)

A lightweight HTTP URL shortener built with Go, PostgreSQL for persistent storage, and Redis for **cache-aside** redirects, **atomic rate limiting**, and **click tracking**.

## Architecture

- **`POST /shorten`** — Rate-limited endpoint that generates a 6-character short code, stores the mapping in PostgreSQL, and returns the shortened URL.
- **`GET /{code}`** — Uses cache-aside lookup:
  1. Checks Redis first (`GET {code}`). On a cache hit, redirects immediately (`302 Found`).
  2. On a cache miss (`redis.Nil`), queries PostgreSQL.
  3. Populates Redis with a **30s TTL** and redirects (`302 Found`).
  4. If Redis is unavailable, falls back gracefully to PostgreSQL so redirects keep working.
  5. Increments an in-memory click counter (`clicks:{code}`) in Redis on every redirect.
- **`GET /stats/{code}`** — Returns the original URL and total click count for a short code as JSON.
- **Atomic Rate Limiting (Redis Lua Script)** — Fixed-window rate limiter on `POST /shorten` (**5 requests/minute per IP**, returning `429 Too Many Requests` when exceeded). Uses a Redis Lua script to execute `INCR` + `EXPIRE` atomically in a single round-trip, avoiding orphaned keys without a TTL if a crash occurs between commands.
- **Automatic Schema Initialization** — Runs `CREATE TABLE IF NOT EXISTS urls (...)` on startup via `internal.Store.InitSchema()`.
- **Request-Scoped Timeouts** — Uses `context.WithTimeout` derived from `r.Context()` so database/cache calls cancel if a client disconnects.
- **Graceful Shutdown** — Listens for `SIGINT`/`SIGTERM` and uses `http.Server.Shutdown()` with a timeout so in-flight requests finish before PostgreSQL and Redis connections close.

## Project Structure

```text
url-shortener/
├── cmd/server/main.go   # HTTP server, routing, handlers, and graceful shutdown
├── internal/store.go    # PostgreSQL (pgxpool) & Redis (go-redis) cache, rate limiter & stats
├── docker-compose.yml   # Local PostgreSQL 16 & Redis 7 containers
└── go.mod