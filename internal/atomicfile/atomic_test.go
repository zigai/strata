package atomicfile_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zigai/strata/internal/atomicfile"
)

func TestWriteFileAtomic(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	targetPath := filepath.Join(tmpDir, "nested", "dir", "config.toml")
	data1 := []byte("version = 1\n")

	if err := atomicfile.Write(targetPath, data1, 0o644); err != nil {
		t.Fatalf("first WriteFileAtomic error: %v", err)
	}

	read1, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatalf("read first file error: %v", err)
	}

	if string(read1) != string(data1) {
		t.Fatalf("first file content = %q, want %q", string(read1), string(data1))
	}

	data2 := []byte("version = 2\n")
	if err := atomicfile.Write(targetPath, data2, 0o644); err != nil {
		t.Fatalf("overwrite WriteFileAtomic error: %v", err)
	}

	read2, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatalf("read overwritten file error: %v", err)
	}

	if string(read2) != string(data2) {
		t.Fatalf("overwritten file content = %q, want %q", string(read2), string(data2))
	}
}

func TestAcquireSweepsStaleTempFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "config.toml")
	stale := filepath.Join(dir, ".config.toml.tmp.123456")
	otherTemp := filepath.Join(dir, ".other.toml.tmp.123456")
	sibling := filepath.Join(dir, "keep.txt")

	for _, path := range []string{stale, otherTemp, sibling} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile %s: %v", path, err)
		}
	}

	lock, err := atomicfile.Acquire(target)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	if err := lock.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale temp file %s still exists (err = %v)", stale, err)
	}

	for _, kept := range []string{otherTemp, sibling} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("unrelated file %s was removed: %v", kept, err)
		}
	}
}
