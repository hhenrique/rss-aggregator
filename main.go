// Command rss-aggregator merges RSS subscriptions into one filtered,
// de-duplicated feed.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"rss-aggregator/internal/fetch"
	"rss-aggregator/internal/store"
	"rss-aggregator/internal/web"
)

func main() {
	if err := run(); err != nil {
		slog.Error("exiting", "error", err)
		os.Exit(1)
	}
}

func duration(name, fallback string, least time.Duration) (time.Duration, error) {
	d, err := time.ParseDuration(cmp.Or(os.Getenv(name), fallback))
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	if d < least {
		return 0, fmt.Errorf("%s must be at least %s", name, least)
	}
	return d, nil
}

func run() (err error) {
	interval, err := duration("RSS_INTERVAL", "30m", time.Minute)
	if err != nil {
		return err
	}
	retention, err := duration("RSS_RETENTION", "720h", 24*time.Hour)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(cmp.Or(os.Getenv("RSS_DB"), "data/rss.db"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()

	poller := fetch.NewPoller(db, interval, retention)
	var wg sync.WaitGroup
	wg.Go(func() { poller.Run(ctx) })
	defer wg.Wait() // before the database closes
	defer stop()

	srv := &http.Server{
		Addr:              cmp.Or(os.Getenv("RSS_ADDR"), "127.0.0.1:8080"),
		Handler:           web.Handler(db, poller, os.Getenv("RSS_PASSWORD")),
		ReadHeaderTimeout: 10 * time.Second,
	}
	wg.Go(func() {
		<-ctx.Done()
		timeout, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(timeout); err != nil {
			srv.Close()
		}
	})
	slog.Info("listening", "address", srv.Addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
