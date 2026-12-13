package mediafence

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func privateDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.Chmod(d, 0700); err != nil {
		t.Fatal(err)
	}
	return d
}

// The child signals only after Arm has synced both the marker and directory,
// then waits without performing cleanup until the parent kills it.
func TestFenceCrashChild(t *testing.T) {
	d := os.Getenv("USB4G_FENCE_CRASH_TEST")
	if d == "" {
		return
	}
	f, err := Open(d)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Arm(); err != nil {
		t.Fatal(err)
	}
	fmt.Println("fence armed")
	time.Sleep(time.Minute)
}

func TestFenceCrashRequiresIndependentProof(t *testing.T) {
	d := privateDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFenceCrashChild$")
	cmd.Env = append(os.Environ(), "USB4G_FENCE_CRASH_TEST="+d)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	line := make([]byte, len("fence armed\n"))
	if _, err = io.ReadFull(stdout, line); err != nil {
		t.Fatal(err)
	}
	if string(line) != "fence armed\n" {
		t.Fatalf("unexpected crash helper output: %q", line)
	}
	if f, err := Open(d); !errors.Is(err, ErrBusy) {
		if f != nil {
			_ = f.Close()
		}
		t.Fatalf("second owner: %v", err)
	}
	if err = cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Wait(); err == nil {
		t.Fatal("child did not crash")
	}
	f, err := Open(d)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = f.Arm(); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatal(err)
	}
	if err = f.ClearAfterProof(ctx, func(context.Context) error { return errors.New("restore not verified") }); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatal(err)
	}
	if err = f.Arm(); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatal(err)
	}
	if err = f.ClearAfterProof(ctx, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err = f.Arm(); err != nil {
		t.Fatal(err)
	}
}

func TestFenceUnexpectedMarkerFailsClosed(t *testing.T) {
	for _, shape := range []string{"empty", "directory", "symlink"} {
		t.Run(shape, func(t *testing.T) {
			d := privateDir(t)
			p := filepath.Join(d, marker)
			var err error
			switch shape {
			case "empty":
				err = os.WriteFile(p, nil, 0600)
			case "directory":
				err = os.Mkdir(p, 0700)
			case "symlink":
				err = os.Symlink(filepath.Join(d, "absent"), p)
			}
			if err != nil {
				t.Fatal(err)
			}
			f, err := Open(d)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err = f.Arm(); !errors.Is(err, ErrRecoveryRequired) {
				t.Fatal(err)
			}
			canceled, cancel := context.WithCancel(context.Background())
			cancel()
			called := false
			if err = f.ClearAfterProof(canceled, func(context.Context) error { called = true; return nil }); !errors.Is(err, ErrRecoveryRequired) || called {
				t.Fatal(err, called)
			}
			if _, err = os.Lstat(p); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFenceDoesNotCreateMissingOrFollowSymlinkDirectory(t *testing.T) {
	d := privateDir(t)
	missing := filepath.Join(d, "absent")
	if f, err := Open(missing); err == nil {
		_ = f.Close()
		t.Fatal("accepted missing directory")
	}
	link := filepath.Join(d, "link")
	if err := os.Symlink(d, link); err != nil {
		t.Fatal(err)
	}
	if f, err := Open(link); err == nil {
		_ = f.Close()
		t.Fatal("accepted symlink directory")
	}
	if err := os.Chmod(d, 0755); err != nil {
		t.Fatal(err)
	}
	if f, err := Open(d); err == nil {
		_ = f.Close()
		t.Fatal("accepted non-private directory")
	} else if !strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
}
