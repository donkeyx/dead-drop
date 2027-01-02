package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/donkeyx/dead-drop/store"
)

// cmdMigrate applies pending Postgres migrations. In prod the Helm hook Job
// runs it before the new pods start.
func cmdMigrate(args []string) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	databaseURL := fs.String("database-url", "", "PostgreSQL URL (default DEADDROP_DATABASE_URL)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	url := *databaseURL
	if url == "" {
		url = os.Getenv("DEADDROP_DATABASE_URL")
	}
	if url == "" {
		fmt.Fprintln(os.Stderr, "migrate: DEADDROP_DATABASE_URL or -database-url is required")
		return exitUsage
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	ran, err := store.MigratePostgres(ctx, url)
	for _, name := range ran {
		log.Info("migration applied", "migration", name)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "migrate: %v\n", err)
		return exitUsage
	}
	required, err := store.RequiredSchemaVersion()
	if err != nil {
		fmt.Fprintf(os.Stderr, "migrate: %v\n", err)
		return exitUsage
	}
	log.Info("migrations up to date", "applied", len(ran), "schema_version", required)
	return exitOK
}
