package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/ingest"
	"github.com/PythonSharpov/auto_file_research/backend/internal/migrate"
	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
	"github.com/PythonSharpov/auto_file_research/backend/internal/search"
	"github.com/PythonSharpov/auto_file_research/backend/internal/server"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
func number(key string, def, maxValue int64) (int64, error) {
	v, err := strconv.ParseInt(env(key, strconv.FormatInt(def, 10)), 10, 64)
	if err != nil || v < 1 || v > maxValue {
		return 0, fmt.Errorf("invalid %s", key)
	}
	return v, nil
}
func settings() (ingest.Config, error) {
	cfg := ingest.Config{Store: env("AFR_STORE", "/data"), Inbox: env("AFR_INBOX", "/inbox"), WatchMode: env("AFR_WATCH_MODE", "stable")}
	cfg.ChildStore = os.Getenv("AFR_CHILD_STORE")
	secs, err := strconv.ParseFloat(env("AFR_WATCH_SECONDS", "2"), 64)
	if err != nil || !(secs >= 0.001 && secs <= 3600) || (cfg.WatchMode != "ready" && cfg.WatchMode != "stable") {
		return cfg, errors.New("invalid watcher settings")
	}
	cfg.WatchInterval = time.Duration(secs * float64(time.Second))
	if cfg.MaxFileBytes, err = number("AFR_MAX_FILE_BYTES", 64<<20, 1<<50); err != nil {
		return cfg, err
	}
	if cfg.MaxBatchBytes, err = number("AFR_MAX_BATCH_BYTES", 128<<20, 1<<50); err != nil {
		return cfg, err
	}
	files, err := number("AFR_MAX_FILES", 32, 100000)
	cfg.MaxFiles = int(files)
	return cfg, err
}

func serve(ctx context.Context, pool *pgxpool.Pool, cfg ingest.Config) error {
	spec, err := os.ReadFile(env("AFR_OPENAPI", "/app/openapi.json"))
	if err != nil || !json.Valid(spec) {
		return errors.New("invalid OpenAPI file")
	}
	app := server.New(pool, cfg, env("AFR_ORIGINS", "http://127.0.0.1:8080,http://localhost:8080"), spec)
	srv := &http.Server{Addr: env("AFR_LISTEN", ":8000"), Handler: app, ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 160 * time.Second, WriteTimeout: 175 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768}
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		stop, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		return srv.Shutdown(stop)
	}
}

func run(ctx context.Context, cmd string) error {
	if cmd == "health" {
		client := http.Client{Timeout: 3 * time.Second}
		res, err := client.Get("http://127.0.0.1:8000/health/ready")
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return errors.New("not ready")
		}
		return nil
	}
	cfg, err := settings()
	if err != nil {
		return err
	}
	width, err := number("AFR_WORKERS", 4, 64)
	if err != nil {
		return err
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	db, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return errors.New("invalid database configuration")
	}
	db.MaxConns = 16
	if cmd == "worker" {
		db.MaxConns = int32(width) + 4
	}
	db.ConnConfig.ConnectTimeout = 5 * time.Second
	db.ConnConfig.RuntimeParams["timezone"] = "UTC"
	pool, err := pgxpool.NewWithConfig(ctx, db)
	if err != nil {
		return errors.New("could not initialize database pool")
	}
	defer pool.Close()
	if cmd == "migrate" {
		if err = migrate.Up(ctx, pool); err != nil {
			return err
		}
		return search.Reindex(ctx, pool, false)
	}
	if err = migrate.Check(ctx, pool); err != nil {
		return err
	}
	if cmd == "search-reindex" {
		return search.Reindex(ctx, pool, true)
	}
	if cmd == "admin-create" || cmd == "admin-recover" {
		line, err := bufio.NewReaderSize(os.Stdin, 2048).ReadSlice('\n')
		if err != nil {
			return errors.New("password line required on stdin")
		}
		return server.Bootstrap(ctx, pool, strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r"), cmd == "admin-recover")
	}
	s := ingest.Service{DB: pool, Config: cfg}
	if cmd == "reconcile" {
		report, err := s.Reconcile(ctx, time.Hour)
		if err != nil {
			return err
		}
		children, err := server.ReconcileArtifacts(ctx, pool, cfg, time.Hour)
		if err != nil {
			return err
		}
		report.Missing = append(report.Missing, children.Missing...)
		report.Corrupt = append(report.Corrupt, children.Corrupt...)
		report.StaleTemps = append(report.StaleTemps, children.StaleTemps...)
		report.Orphans = append(report.Orphans, children.Orphans...)
		if err = json.NewEncoder(os.Stdout).Encode(report); err != nil {
			return err
		}
		if report.Dirty() {
			return errors.New("storage inconsistencies detected")
		}
		return nil
	}
	if err = server.RequireAdmin(ctx, pool); err != nil {
		return err
	}
	switch cmd {
	case "admin-check":
		return nil
	case "dispatch":
		key := os.Getenv("AFR_RUNNER_SECRET")
		if len(key) < 32 {
			return errors.New("runner secret required")
		}
		queue.ServeOperations(ctx, pool, 2)
		go server.AuditChildren(ctx, pool, cfg)
		srv := http.Server{Addr: ":8010", Handler: server.Dispatcher(pool, cfg, key), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 60 * time.Second, WriteTimeout: 65 * time.Second}
		go func() { <-ctx.Done(); _ = srv.Close() }()
		return srv.ListenAndServe()
	case "api":
		return serve(ctx, pool, cfg)
	case "watcher":
		return s.Watch(ctx)
	case "worker":
		return queue.Run(ctx, pool, int(width), 15*time.Second)
	default:
		return errors.New("unknown command")
	}
}
func main() {
	if len(os.Args) != 2 {
		log.Fatal("expected one command")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1]); err != nil && !errors.Is(err, context.Canceled) {
		var pgErr *pgconn.PgError
		var connErr *pgconn.ConnectError
		switch {
		case errors.As(err, &pgErr):
			log.Fatalf("PostgreSQL %s: %s", pgErr.Code, pgErr.Message)
		case errors.As(err, &connErr):
			log.Fatal("PostgreSQL connection failed")
		default:
			log.Fatal(err)
		}
	}
}
