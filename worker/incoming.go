package worker

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SweepIncoming removes old publication folders directly under a media root
// or under one artist. Normal albums and symlinks are left in place.
func SweepIncoming(ctx context.Context, library string, cutoff time.Time, folders ...string) (int, error) {
	root, err := os.OpenRoot(library)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	removed := 0
	var sweepErr error
	var sweep func(string, bool)
	sweep = func(folder string, artists bool) {
		entries, err := fs.ReadDir(root.FS(), folder)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				sweepErr = errors.Join(sweepErr, err)
			}
			return
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return
			}
			if !entry.IsDir() {
				continue
			}
			path := filepath.Join(folder, entry.Name())
			if !strings.HasPrefix(entry.Name(), incomingPrefix) {
				if artists {
					sweep(path, false)
				}
				continue
			}
			info, err := root.Lstat(path)
			if err != nil {
				sweepErr = errors.Join(sweepErr, err)
			} else if info.IsDir() && info.ModTime().Before(cutoff) {
				if err := root.RemoveAll(path); err != nil {
					sweepErr = errors.Join(sweepErr, err)
				} else {
					removed++
				}
			}
		}
	}
	for _, folder := range folders {
		info, err := root.Lstat(folder)
		if err == nil && info.IsDir() {
			sweep(folder, true)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			sweepErr = errors.Join(sweepErr, err)
		}
	}
	return removed, errors.Join(sweepErr, ctx.Err())
}
