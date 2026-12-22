package atomicfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Lock is an exclusive advisory lock held by one writer of a target file.
type Lock struct {
	file *os.File
}

// Acquire blocks until the caller holds the writer lock for targetPath. The
// lock lives on a ".<name>.lock" file beside the target rather than on the
// target itself, because an atomic write replaces the target's inode. The lock
// file is left in place: removing it would let a waiting writer lock an
// unlinked file while a new writer locks its replacement. A missing parent
// directory is created.
func Acquire(targetPath string) (*Lock, error) {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, defaultDirPerm); err != nil {
		return nil, fmt.Errorf("create directory %s: %w", dir, err)
	}

	lockPath := filepath.Join(dir, "."+filepath.Base(targetPath)+".lock")

	file, err := os.OpenFile(lockPath, os.O_RDONLY|os.O_CREATE, defaultFilePerm)
	if err != nil {
		return nil, fmt.Errorf("open lock file %s: %w", lockPath, err)
	}

	if err := lockFile(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock %s: %w", lockPath, err)
	}

	sweepStaleTempFiles(targetPath)

	return &Lock{file: file}, nil
}

// Release gives up the lock.
func (l *Lock) Release() error {
	unlockErr := unlockFile(l.file)
	closeErr := l.file.Close()

	if unlockErr != nil {
		return fmt.Errorf("unlock %s: %w", l.file.Name(), unlockErr)
	}

	if closeErr != nil {
		return fmt.Errorf("close lock file %s: %w", l.file.Name(), closeErr)
	}

	return nil
}

const maxSymlinkHops = 40

var errTooManySymlinks = errors.New("too many levels of symbolic links")

// Resolve returns the file a write to targetPath replaces: the end of its
// symlink chain, even when that end does not exist yet, so a write updates the
// linked file instead of replacing the link.
func Resolve(targetPath string) (string, error) {
	return resolvePath(targetPath, 0)
}

func resolvePath(targetPath string, depth int) (string, error) {
	if targetPath == "" {
		return "", nil
	}

	if depth > maxSymlinkHops {
		return "", fmt.Errorf("resolve %s: %w", targetPath, errTooManySymlinks)
	}

	resolved, err := filepath.EvalSymlinks(targetPath)
	if err == nil {
		return resolved, nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		// EvalSymlinks reports a loop with its own error text; stat names the
		// operating system's error, such as ELOOP.
		if _, statErr := os.Stat(targetPath); statErr != nil {
			err = statErr
		}

		return "", fmt.Errorf("resolve %s: %w", targetPath, err)
	}

	dir := filepath.Dir(targetPath)
	resolvedDir := dir

	if dir != targetPath {
		resolvedDir, err = resolvePath(dir, depth)
		if err != nil {
			return "", err
		}
	}

	candidate := targetPath
	if dir != targetPath {
		candidate = filepath.Join(resolvedDir, filepath.Base(targetPath))
	}

	info, statErr := os.Lstat(candidate)
	if errors.Is(statErr, fs.ErrNotExist) || statErr == nil && info.Mode()&fs.ModeSymlink == 0 {
		return candidate, nil
	}

	if statErr != nil {
		return "", fmt.Errorf("stat %s: %w", candidate, statErr)
	}

	link, err := os.Readlink(candidate)
	if err != nil {
		return "", fmt.Errorf("read symlink %s: %w", candidate, err)
	}

	if !filepath.IsAbs(link) {
		link = filepath.Join(resolvedDir, link)
	}

	return resolvePath(link, depth+1)
}

func tempFilePrefix(targetPath string) string {
	return "." + filepath.Base(targetPath) + ".tmp."
}

func sweepStaleTempFiles(targetPath string) {
	dir := filepath.Dir(targetPath)
	prefix := tempFilePrefix(targetPath)

	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}

		_ = os.Remove(filepath.Join(dir, entry.Name()))
	}
}
