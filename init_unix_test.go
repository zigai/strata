//go:build unix

package strata_test

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/zigai/strata"
)

// A path Init cannot stat, for a reason other than not existing, is reported
// rather than taken as free. A symlink that points at itself fails stat with
// ELOOP, and must be neither replaced nor reported as an existing file.
func TestInitReportsStatErrors(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.Symlink(path, path); err != nil {
		t.Fatal(err)
	}

	err := strata.Init[demoConfig](path)
	if !errors.Is(err, syscall.ELOOP) || errors.Is(err, strata.ErrFileExists) {
		t.Fatalf("err = %v, want the stat error ELOOP", err)
	}

	if target, err := os.Readlink(path); err != nil || target != path {
		t.Fatalf("symlink = %q, %v; want it untouched", target, err)
	}
}

// The link names the format when the file it points to has an extension no
// format claims.
func TestWritesThroughSymlinkToUnknownExtensionUseTheLinkFormat(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	link := filepath.Join(dir, "config.toml")
	target := filepath.Join(dir, "config.cfg")

	if err := os.Symlink("config.cfg", link); err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct {
		name     string
		write    func() error
		wantPort int
	}{
		{name: "Init", write: func() error { return strata.Init[demoConfig](link) }, wantPort: 8080},
		{name: "Set", write: func() error { return strata.Set[demoConfig](link, "server_port", 9001) }, wantPort: 9001},
		{name: "Unset", write: func() error { return strata.Unset[demoConfig](link, "server_port") }, wantPort: 8080},
		{name: "Save", write: func() error { return strata.Save(link, demoConfig{ServerPort: 9002}) }, wantPort: 9002},
	} {
		if err := step.write(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}

		got, err := strata.Load[demoConfig](strata.WithPath(link), strata.WithFormats("toml"))
		if err != nil {
			t.Fatalf("Load after %s: %v", step.name, err)
		}

		if got.ServerPort != step.wantPort {
			t.Fatalf("port after %s = %d, want %d", step.name, got.ServerPort, step.wantPort)
		}

		if written, err := os.Readlink(link); err != nil || written != "config.cfg" {
			t.Fatalf("link after %s = %q, %v; want it untouched", step.name, written, err)
		}

		if info, err := os.Lstat(target); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("target after %s: %v, %v", step.name, info, err)
		}
	}
}
