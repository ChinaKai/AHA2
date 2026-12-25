package knowledgevault

import (
	"context"
	"io"
	"os"
	"path"
	"path/filepath"
	"time"
)

// Use directory names only as an existence hint, never as permission to
// return a row or to hash a path. Ambiguous names, missing files, and
// failed or sparse listings take the original rooted Stat path.
func (v recentGitView) deferredPaths(ctx context.Context, root *os.Root, entries []*IndexEntry, includeUnchanged bool) (map[string]bool, int) {
	groups := make(map[string][]string)
	for _, entry := range entries {
		if v.canDeferStat(entry.Path, includeUnchanged) {
			dir, _ := path.Split(entry.Path)
			groups[dir] = append(groups[dir], entry.Path)
		}
	}
	deferred := make(map[string]bool)
	dirs := 0
	for dir, paths := range groups {
		if ctx.Err() != nil {
			break
		}
		if len(paths) < 3 {
			continue
		}
		dirs++
		// Retain the trailing separator to require a directory.
		name := filepath.FromSlash(dir)
		if name == "" {
			name = "."
		}
		f, err := root.Open(name)
		if err != nil {
			continue
		}
		// Bound work even if an indexed folder also contains millions of
		// unrelated files. No negative result is inferred from a listing.
		names, err := f.Readdirnames(max(128, 4*len(paths)))
		f.Close()
		if err != nil && err != io.EOF {
			continue
		}
		found := make(map[string]bool, len(names))
		for _, base := range names {
			found[base] = true
		}
		for _, relative := range paths {
			if found[path.Base(relative)] {
				deferred[relative] = true
			}
		}
	}
	return deferred, dirs
}

func recentStat(root *os.Root, relative string) (time.Time, bool, bool) {
	info, err := root.Stat(filepath.FromSlash(relative))
	if err != nil {
		return time.Time{}, false, os.IsNotExist(err)
	}
	return info.ModTime(), true, info.Mode().IsRegular()
}
