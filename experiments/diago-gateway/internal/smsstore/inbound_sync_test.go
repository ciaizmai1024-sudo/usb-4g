//go:build linux || darwin

package smsstore

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestInboundSyncExplicitMigrationAndPersistentGap(t *testing.T) {
	ctx := context.Background()
	path := DBPath(t)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	profile := strings.Repeat("a", 64)
	var version int
	if err = s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 3 {
		t.Fatal("unexpected automatic migration", version, err)
	}
	old, err := s.BeginHistory(ctx, profile, "SM", "g")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishHistory(ctx, old, "g"); err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareInboundSync(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareInboundSync(ctx); err != nil {
		t.Fatal(err)
	}
	needs, epoch, err := s.InboundSyncState(ctx, profile)
	if err != nil || !needs || epoch != 0 {
		t.Fatal(needs, epoch, err)
	}
	epoch, err = s.MarkInboundGap(ctx, profile)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CompleteInboundScan(ctx, profile, epoch, old, "g"); !errors.Is(err, ErrConflict) {
		t.Fatal("old scan cleared new gap", err)
	}
	job, err := s.BeginHistory(ctx, profile, "SM", "g")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CompleteInboundScan(ctx, profile, epoch, job, "g"); !errors.Is(err, ErrConflict) {
		t.Fatal("incomplete scan cleared gap", err)
	}
	if err = s.FinishHistory(ctx, job, "g"); err != nil {
		t.Fatal(err)
	}
	if err = s.CompleteInboundScan(ctx, profile, epoch, job, "wrong-generation"); !errors.Is(err, ErrConflict) {
		t.Fatal("wrong generation accepted", err)
	}
	epoch2, err := s.MarkInboundGap(ctx, profile)
	if err != nil || epoch2 <= epoch {
		t.Fatal(epoch2, err)
	}
	if err = s.CompleteInboundScan(ctx, profile, epoch, job, "g"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale completion accepted", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	needs, got, err := s.InboundSyncState(ctx, profile)
	if err != nil || !needs || got != epoch2 {
		t.Fatal("gap not durable", needs, got, err)
	}
	if err = s.CompleteInboundScan(ctx, profile, epoch2, job, "g"); !errors.Is(err, ErrConflict) {
		t.Fatal("pre-gap job accepted", err)
	}
	next, err := s.BeginHistory(ctx, profile, "SM", "next")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishHistory(ctx, next, "next"); err != nil {
		t.Fatal(err)
	}
	if err = s.CompleteInboundScan(ctx, profile, epoch2, next, "next"); err != nil {
		t.Fatal(err)
	}
	needs, _, err = s.InboundSyncState(ctx, profile)
	if err != nil || needs {
		t.Fatal(needs, err)
	}
}
