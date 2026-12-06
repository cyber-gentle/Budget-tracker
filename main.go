package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"spendly/internal/app"
)

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	host := os.Getenv("SPENDLY_HOST")
	if host == "" {
		host = "127.0.0.1"
	}

	if os.Getenv("TURSO_DATABASE_URL") != "" && os.Getenv("SPENDLY_DB_PATH") == "" {
		log.Fatal("Cloud databases are no longer supported. Export your database to SQLite and set SPENDLY_DB_PATH, or unset TURSO_DATABASE_URL to start locally.")
	}
	db, err := app.NewDBStore(os.Getenv("SPENDLY_DB_PATH"))
	if err != nil {
		log.Fatalf("database error: %v", err)
	}

	server := app.NewApp(db)

	srv := &http.Server{
		Addr:    net.JoinHostPort(host, port),
		Handler: server,
		// Timeouts: without these a slow client holds a connection open
		// indefinitely (slowloris), exhausting the server's file descriptors.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		log.Printf("Spendly server listening at %s", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	<-quit
	log.Println("Shutting down server...")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		log.Fatalf("Server forced to shutdown: %v", err)
	}

	log.Println("Closing database...")
	if err := db.Close(); err != nil {
		log.Printf("Database close error: %v", err)
	}

	log.Println("Server exiting")
}
