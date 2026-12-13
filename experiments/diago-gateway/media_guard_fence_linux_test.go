package gateway

import (
	"context"
	"errors"
	"os"
	"testing"

	"example.com/usb4g/diago-gateway/internal/mediafence"
)

type interlockFunc func() error

func (f interlockFunc) Arm() error { return f() }

func TestMediaGuardInterlockChecksBeforeFactory(t *testing.T) {
	var g MediaGuard
	ctx := context.Background()
	valid := true
	called := false
	factory := func(context.Context) (ManagedMedia, error) { called = true; return new(managedFake), nil }
	for _, f := range []MediaInterlock{nil, interlockFunc(func() error { return mediafence.ErrRecoveryRequired }), interlockFunc(func() error { valid = false; return nil })} {
		_, err := g.OpenFenced(ctx, func() bool { return valid }, f, factory)
		if !errors.Is(err, ErrMediaRecovery) || called {
			t.Fatalf("unsafe startup: %v (factory called=%t)", err, called)
		}
	}
}

func TestMediaGuardFenceSurvivesCleanClose(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := mediafence.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var g MediaGuard
	valid := func() bool { return true }
	m, err := g.OpenFenced(ctx, valid, f, fakeOpen(new(managedFake)))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = g.OpenFenced(ctx, valid, f, fakeOpen(new(managedFake))); !errors.Is(err, mediafence.ErrRecoveryRequired) {
		t.Fatalf("clean close was mistaken for independent proof: %v", err)
	}
	if err = f.ClearAfterProof(ctx, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	m, err = g.OpenFenced(ctx, valid, f, fakeOpen(new(managedFake)))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
}
