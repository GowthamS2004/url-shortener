# URL Shortener (Go + PostgreSQL + Redis)

A lightweight HTTP URL shortener built with Go, PostgreSQL for persistent storage, and Redis using the **cache-aside** pattern for fast redirects.

## Architecture

- **`POST /shorten`** — Generates a 6-character short code, stores the mapping in PostgreSQL, and returns the shortened URL.
- **`GET /{code}`** — Uses cache-aside lookup:
  1. Checks Redis first (`GET {code}`). On a cache hit, redirects immediately (`302 Found`).
  2. On a cache miss (`redis.Nil`), queries PostgreSQL.
  3. Populates Redis with a **30s TTL** and redirects (`302 Found`).
  4. If Redis is unavailable, falls back gracefully to PostgreSQL so redirects keep working.
- **Automatic Schema Initialization** — Runs `CREATE TABLE IF NOT EXISTS urls (...)` on startup via `internal.Store.InitSchema()`.
- **Request-Scoped Timeouts** — Uses `context.WithTimeout` derived from `r.Context()` so database/cache calls cancel if a client disconnects.

## Project Structure

```text
url-shortener/
├── cmd/server/main.go   # HTTP server, routing, and handlers
├── internal/store.go    # PostgreSQL (pgxpool) & Redis (go-redis) cache-aside store
├── docker-compose.yml   # Local PostgreSQL 16 & Redis 7 containers
└── go.mod
