package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/lib/pq"
	"github.com/shrimpsizemoose/kanelbulle/internal/admin"
	"github.com/shrimpsizemoose/kanelbulle/internal/events"
	"github.com/shrimpsizemoose/kanelbulle/internal/progress"
	"github.com/shrimpsizemoose/kanelbulle/internal/tokens"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	dsn := os.Getenv("KANELBULLE_DATABASE_URL")
	if dsn == "" {
		return fmt.Errorf("KANELBULLE_DATABASE_URL is required")
	}
	credential := os.Getenv("KANELBULLE_SERVICE_TOKEN")
	if credential == "" {
		return fmt.Errorf("KANELBULLE_SERVICE_TOKEN is required")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return fmt.Errorf("invalid PostgreSQL configuration")
	}
	defer db.Close()
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = db.PingContext(ctx)
	cancel()
	if err != nil {
		return fmt.Errorf("cannot connect to PostgreSQL; check connection settings")
	}
	handler, err := tokens.NewHandler(db, credential)
	if err != nil {
		return err
	}
	progressHandler, err := progress.NewHandler(db, credential)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", healthHandler(db.PingContext))
	mux.Handle(tokens.Path, handler)
	mux.Handle(tokens.RotatePath, handler)
	mux.Handle(progress.Path, progressHandler)
	mux.Handle(events.Path, events.NewHandler(db))
	mux.Handle("/admin", admin.NewHandler(db))
	mux.Handle("GET /admin/{$}", http.RedirectHandler("/admin", http.StatusTemporaryRedirect))
	mux.Handle("/admin/courses/{course_code}", admin.NewCourseHandler(db))
	mux.Handle("/admin/courses/{course_code}/labs/{lab_code}", admin.NewLabHandler(db))
	mux.Handle("GET /admin/static/", http.StripPrefix("/admin/", admin.Static()))
	addr := os.Getenv("KANELBULLE_LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8433"
	}
	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	stop, cancelStop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancelStop()
	serveError := make(chan error, 1)
	log.Printf("Kanelbulle v2 listening on %s", addr)
	go func() { serveError <- server.ListenAndServe() }()
	select {
	case err := <-serveError:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-stop.Done():
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			_ = server.Close()
			return err
		}
	}
	return nil
}
