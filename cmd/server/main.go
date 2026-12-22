package main

import (
	"context"
	"encoding/json"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
	"url-shortener/internal"
)

const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func generateCode(length int) string {
	b := make([]byte, length)
	for i := range b {
		b[i] = charset[rand.IntN(len(charset))]
	}
	return string(b)
}

func main() {
	connString := os.Getenv("DATABASE_URL")
	if connString == "" {
		connString = "postgres://hcuser:hcpass@localhost:5432/healthchecker?sslmode=disable"
	}

	dbCtx, dbCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer dbCancel()

	redisAddr := os.Getenv("REDIS_ADDR")
	if redisAddr == "" {
		redisAddr = "localhost:6379"
	}
	s, err := internal.New(dbCtx, connString, redisAddr)
	if err != nil {
		log.Fatalf("failed to connect to database: %v", err)
	}
	defer s.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /shorten", func(w http.ResponseWriter, r *http.Request) {

		ip,_, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil{
			ip = r.RemoteAddr
		}

		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()

		allowed, err := s.AllowRequest(ctx,ip, 5, time.Minute)
		if err != nil{
			log.Println("rate limiter error", err)
		} else if !allowed{
			http.Error(w,"rate limit exceeded, try again later", http.StatusTooManyRequests)
			return
		}

		var req struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.URL == "" {
			http.Error(w, "invalid or empty url", http.StatusBadRequest)
			return
		}

		code := generateCode(6)
		if err = s.Save(ctx, code, req.URL); err != nil {
			http.Error(w, "failed to save url", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"code":      code,
			"short_url": "http://localhost:8080/" + code,
		})
	})

	mux.HandleFunc("GET /{code}", func(w http.ResponseWriter, r *http.Request) {
		code := r.PathValue("code")

		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()

		originalURL, found, err := s.Get(ctx, code)

		if err != nil {
			http.Error(w, "short code not found", http.StatusInternalServerError)
			return
		}
		if !found {
			http.Error(w, "short code not found", http.StatusNotFound)
			return
		}

		if err := s.IncrementClicks(ctx, code); err != nil {
			log.Println("failed to increment clicks:", err)
		}

		http.Redirect(w, r, originalURL, http.StatusFound)
	})

	jwtSecret := []byte(os.Getenv("JWT_SECRET"))
	if len(jwtSecret) == 0 {
		jwtSecret = []byte("dev-secret-change-in-production")
	}

	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request){
		var req struct{
			Username string `json:"username"`
			Password string `json:"password"`
		}

		if err := json.NewDecoder(r.Body).Decode(&req); err != nil{
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}

		if req.Username != "admin" || req.Password != "secret"{
			http.Error(w, "invalid credentials", http.StatusUnauthorized)
			return
		}

		token, err := internal.GenerateToken(jwtSecret, req.Username)
		if err != nil{
			http.Error(w, "failed to sign token", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"token" : token})
	})

	mux.HandleFunc("GET /stats/{code}", internal.AuthMiddleware(jwtSecret, func(w http.ResponseWriter, r *http.Request){
		code := r.PathValue("code")

		ctx, cancel := context.WithTimeout(r.Context(), 5 * time.Second)
		defer cancel()

		originalURL, found, err := s.Get(ctx, code)
		if err != nil{
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		if !found{
			http.Error(w, "short code not found", http.StatusNoContent)
			return
		}

		clicks, err := s.GetClicks(ctx, code)
		if err != nil{
			http.Error(w, "failed to fetch Stats", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application-json")
		json.NewEncoder(w).Encode(map[string]any{
			"code" : code,
			"original_url" : originalURL,
			"clicks": clicks,
		})
	}))

	workerCtx, stopWorker := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				if err := s.FlushClicks(workerCtx); err != nil {
					log.Println("click flush failed:", err)
				}
			case <-workerCtx.Done():
				// One final flush on shutdown
				flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := s.FlushClicks(flushCtx); err != nil {
					log.Println("final click flush failed:", err)
				}
				return
			}
		}
	}()


	srv := http.Server{
		Addr: ":8080",
		Handler: mux,
	}

	go func(){
		log.Println("Server listening on :8080")
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed{
			log.Fatalf("server failed: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("Shutting down server...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil{
		log.Println("forced shutdown: %v", err)
	}
	stopWorker()
	wg.Wait()

	log.Println("Server exited cleanly")
}
