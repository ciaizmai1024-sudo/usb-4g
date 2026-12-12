package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"example.com/usb4g/diago-gateway/internal/gatewayapp"
	"example.com/usb4g/diago-gateway/internal/smsstore"
	"example.com/usb4g/diago-gateway/internal/smsweb"
)

func main() {
	if err := run(os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "usb4gd:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 1 && args[0] == "web-verifier" {
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 258))
		if err != nil {
			return err
		}
		verifier, err := smsweb.Verifier(strings.TrimSuffix(string(data), "\n"))
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(os.Stdout, verifier)
		return err
	}
	if len(args) > 0 && args[0] == "db-import-smsatbox" {
		if len(args) != 4 {
			return errors.New("usage: db-import-smsatbox /absolute/dest.db /absolute/offline-source.db stable-profile-id")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		s, err := smsstore.Open(ctx, args[1])
		if err != nil {
			return err
		}
		defer s.Close()
		count, err := s.ImportV3(ctx, args[2], args[3])
		if err != nil {
			return err
		}
		fmt.Printf("imported SMS rows: %d\n", count)
		return nil
	}
	if len(args) > 0 && (args[0] == "db-check" || args[0] == "db-backup") {
		backup := args[0] == "db-backup"
		if (!backup && len(args) != 2) || (backup && len(args) != 3) {
			return errors.New("usage: db-check /absolute/db OR db-backup /absolute/db /absolute/backup")
		}
		if _, err := os.Lstat(args[1]); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		s, err := smsstore.Open(ctx, args[1])
		if err != nil {
			return err
		}
		defer s.Close()
		if err = s.Check(ctx); err != nil {
			return err
		}
		if backup {
			return s.Backup(ctx, args[2])
		}
		fmt.Println("ok")
		return nil
	}
	return gatewayapp.RunUnifiedCLI(args)
}
