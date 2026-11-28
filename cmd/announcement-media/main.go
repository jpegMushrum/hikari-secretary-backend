package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/config"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/publicationmedia"
)

func run() error {
	dir := flag.String("dir", "", "directory for trial restore")
	flag.Parse()
	if flag.NArg() != 1 {
		return fmt.Errorf("usage: announcement-media [-dir directory] migrate|verify|restore")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	url, err := config.LoadDatabaseURL()
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	count, err := publicationmedia.Archive(ctx, pool, flag.Arg(0), *dir)
	fmt.Printf("Checked %d attachment references\n", count)
	return err
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
