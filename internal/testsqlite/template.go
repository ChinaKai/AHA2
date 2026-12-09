package testsqlite

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// Template caches an empty, fully migrated SQLite database for test fixtures.
// Use it when the test needs the current schema but does not exercise the
// initial migration. The opener must open a file-backed database and close
// all of its connections on Close.
// Open requires a writable parent directory for path. The template snapshot
// is built in a temporary directory under the first fixture's parent.
type Template[T io.Closer] struct {
	open  func(context.Context, string) (T, error)
	mu    sync.Mutex
	image []byte
}

// NewTemplate uses open to initialize the template and open each fixture copy.
func NewTemplate[T io.Closer](open func(context.Context, string) (T, error)) *Template[T] {
	return &Template[T]{open: open}
}

// Open copies the template to a new path in an existing fixture directory and
// opens it with the original opener. The caller owns the returned database and
// its files. Each path must be used for only one copy.
func (t *Template[T]) Open(ctx context.Context, path string) (T, error) {
	var zero T
	image, err := t.snapshot(ctx, filepath.Dir(path))
	if err != nil {
		return zero, fmt.Errorf("initialize SQLite fixture template: %w", err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return zero, fmt.Errorf("create SQLite fixture copy: %w", err)
	}
	_, writeErr := file.Write(image)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return zero, errors.Join(fmt.Errorf("write SQLite fixture copy: %w", err), os.Remove(path))
	}
	return t.open(ctx, path)
}

func (t *Template[T]) snapshot(ctx context.Context, parent string) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.image != nil {
		return t.image, nil
	}
	dir, err := os.MkdirTemp(parent, "sqlite-template-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "template.db")
	db, err := t.open(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := db.Close(); err != nil {
		return nil, err
	}
	// The last connection normally checkpoints and deletes the WAL on close.
	// A remaining WAL could contain pages absent from the main file.
	if _, err := os.Stat(path + "-wal"); err == nil {
		return nil, fmt.Errorf("WAL remains after closing template database")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	image, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	t.image = image
	return image, nil
}
