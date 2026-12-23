package app

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"
)

// Ping reads from the database, which a broken connection, an expired token or
// a missing table all make fail.
func (s *DBStore) Ping(ctx context.Context) error {
	var one int
	err := s.db.QueryRowContext(ctx, "SELECT 1 FROM users LIMIT 1").Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // no accounts yet
	}
	return err
}

// healthCheck answers 200 when the app can read its records and 503 when it
// cannot, for a monitoring service to watch. The address is public, so a result
// is reused for a few seconds and the reason is only written to the log.
func (app *App) healthCheck() http.HandlerFunc {
	var (
		mu      sync.Mutex
		checked time.Time
		failure error
	)
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if time.Since(checked) > 10*time.Second {
			// Not the request's context: a visitor who leaves early is not a fault.
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			failure = app.DB.Ping(ctx)
			cancel()
			checked = time.Now()
			if failure != nil {
				log.Printf("health check failed: %v", failure)
			}
		}
		err := failure
		mu.Unlock()

		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}
}
