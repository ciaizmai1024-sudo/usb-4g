// usb4g-db-prepare explicitly backs up an offline v3 database before upgrading
// it to v4. It never opens a modem or starts network services.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"example.com/usb4g/diago-gateway/internal/smsstore"
)

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("usb4g-db-prepare", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	database := fs.String("database", "", "absolute path of existing offline v3 database")
	backup := fs.String("backup", "", "absolute path of new backup on a verified persistent filesystem")
	confirmed := fs.Bool("confirm-offline-v4", false, "confirm downtime, backup destination and v4 rollback limitations")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*confirmed || *database == "" || *backup == "" || fs.NArg() != 0 || !filepath.IsAbs(*database) || !filepath.IsAbs(*backup) || filepath.Clean(*database) != *database || filepath.Clean(*backup) != *backup || *database == *backup {
		return errors.New("specify distinct absolute database and backup paths and confirm offline v4 upgrade")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	store, err := smsstore.OpenExistingV3ForUpgrade(ctx, *database)
	if err != nil {
		return err
	}
	defer store.Close()
	sum, err := store.OnlineBackup(ctx, *backup)
	if err != nil {
		return fmt.Errorf("backup failed; no upgrade attempted: %w", err)
	}
	// Sync the containing directory before modifying the source so the new
	// backup filename survives a crash as far as the filesystem supports it.
	dir, err := os.Open(filepath.Dir(*backup))
	if err == nil {
		err = dir.Sync()
		err = errors.Join(err, dir.Close())
	}
	if err != nil {
		return fmt.Errorf("backup directory sync failed; no upgrade attempted: %w", err)
	}
	if _, err = fmt.Fprintf(out, "backup_sha256=%s backup_integrity=ok\n", sum); err != nil {
		return errors.New("cannot report backup; no upgrade attempted")
	}
	if err = store.PrepareInboundSync(ctx); err != nil {
		return fmt.Errorf("upgrade failed; verified backup retained: %w", err)
	}
	if err = store.Check(ctx); err != nil {
		return fmt.Errorf("post-upgrade check failed; verified backup retained: %w", err)
	}
	_, err = fmt.Fprintln(out, "schema=4 integrity=ok; SMS receive remains disabled")
	return err
}
func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "usb4g-db-prepare:", err)
		os.Exit(1)
	}
}
