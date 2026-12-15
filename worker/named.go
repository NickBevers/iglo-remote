package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	incomingPrefix  = ".iglo-incoming-"
	maxNameAttempts = 100
)

// MediaFile names a staged file and its final name within an album.
type MediaFile struct {
	Source string
	Name   string
}

// PublishNamed stages files on the share before a single exclusive rename.
// An empty extension publishes a folder. A single file uses its extension.
// commit coordinates the final rename with cancellation in the caller.
func PublishNamed(ctx context.Context, source, root, folder, base, extension string, files []MediaFile, limit int64, mountOK func() bool, commit func(func() error) error) (string, error) {
	dir := filepath.Join(root, folder)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !mountOK() {
		return "", errors.New("output share is unavailable; nothing was published")
	}
	created, err := makeNamedDirs(root, folder)
	var published string
	defer func() {
		if published == "" {
			for i := len(created) - 1; i >= 0; i-- {
				createdDir := created[i]
				// Leave audio and videos in place for library scanners.
				if filepath.Dir(createdDir.path) == root {
					continue
				}
				if info, err := os.Lstat(createdDir.path); err == nil && os.SameFile(info, createdDir.info) {
					_ = syscall.Rmdir(createdDir.path)
				}
			}
		}
	}()
	if err != nil {
		return "", err
	}
	temp, err := os.MkdirTemp(dir, incomingPrefix)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	if err := copyAlbum(ctx, source, temp, files, limit); err != nil {
		return "", err
	}
	incoming := temp
	if extension == "" {
		if err := shareMode(temp); err != nil {
			return "", err
		}
	} else {
		incoming = filepath.Join(temp, files[0].Name)
	}
	if !mountOK() {
		return "", errors.New("output share disappeared before publication")
	}
	err = commit(func() error {
		for suffix := 1; suffix <= maxNameAttempts; suffix++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := base + extension
			if suffix > 1 {
				name = fmt.Sprintf("%s (%d)%s", base, suffix, extension)
			}
			err := renameExclusive(incoming, filepath.Join(dir, name))
			if err == nil {
				published = filepath.Join(folder, name)
			}
			if !errors.Is(err, os.ErrExist) {
				return err
			}
		}
		return errors.New("could not find an available output name")
	})
	return published, err
}

type createdDirectory struct {
	path string
	info os.FileInfo
}

// Record only directories this call created, so a failed copy can clean up
// without removing a preexisting empty artist folder.
func makeNamedDirs(root, folder string) ([]createdDirectory, error) {
	if !filepath.IsLocal(folder) {
		return nil, errors.New("invalid output folder")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return nil, errors.New("output must not be a symbolic link")
	}
	dir := root
	var created []createdDirectory
	for part := range strings.SplitSeq(filepath.Clean(folder), string(filepath.Separator)) {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			mkdirErr := os.Mkdir(dir, 0775)
			if mkdirErr != nil && !errors.Is(mkdirErr, os.ErrExist) {
				return created, mkdirErr
			}
			info, err = os.Lstat(dir)
			if mkdirErr == nil && err == nil && info.IsDir() {
				created = append(created, createdDirectory{path: dir, info: info})
			}
		}
		if err != nil {
			return created, err
		}
		if !info.IsDir() {
			return created, errors.New("output must be a directory without a symbolic link")
		}
	}
	return created, nil
}

func copyAlbum(ctx context.Context, source, target string, files []MediaFile, limit int64) error {
	for _, file := range files {
		for _, name := range []string{file.Source, file.Name} {
			if name == "" || name == "." || name == ".." || name != filepath.Base(name) {
				return errors.New("invalid media filename")
			}
		}
		path := filepath.Join(source, file.Source)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > limit {
			return errors.New("processing produced no valid bounded media file")
		}
		if err := copyMedia(ctx, path, filepath.Join(target, file.Name), info, limit); err != nil {
			return err
		}
	}
	return nil
}
