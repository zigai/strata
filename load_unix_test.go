//go:build unix

package strata_test

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/zigai/strata"
)

func TestLoadAndSetRejectFIFOPathWithoutBlocking(t *testing.T) {
	t.Parallel()

	type config struct {
		Port int `toml:"port"`
	}

	for _, tc := range []struct {
		name string
		run  func(path string) error
	}{
		{
			name: "WithPath",
			run: func(path string) error {
				_, err := strata.Load[config](strata.WithPath(path), strata.WithFormats("toml"))
				return err
			},
		},
		{
			name: "WithOptionalPath",
			run: func(path string) error {
				_, err := strata.Load[config](
					strata.WithOptionalPath(path),
					strata.WithFormats("toml"),
				)

				return err
			},
		},
		{
			name: "Set",
			run: func(path string) error {
				return strata.Set[config](path, "port", 8080)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fifo := filepath.Join(t.TempDir(), "config.toml")
			if err := syscall.Mkfifo(fifo, 0o600); err != nil {
				t.Fatalf("Mkfifo: %v", err)
			}

			done := make(chan error, 1)

			go func() {
				done <- tc.run(fifo)
			}()

			select {
			case err := <-done:
				if err == nil {
					t.Fatalf("%s on FIFO returned nil, want error", tc.name)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("%s blocked on FIFO", tc.name)
			}
		})
	}
}
