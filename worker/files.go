// Package worker shares durable state, admission and safe publication between
// native media workers. Inputs and job policies remain with each worker.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func Save(dir string, state any) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".queue-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(dir, "queue.json"))
}

// Admission says who decides when a worker may start new work.
type Admission int

const (
	// Held is a manager lease of 0, an expired lease, or a missing or
	// unreadable file. New work waits.
	Held Admission = iota
	// Leased is a manager lease that still runs. New work may start.
	Leased
	// Native is -1: the manager does not control the worker, so native and
	// manual controls decide.
	Native
)

// ReadAdmission reads the lease file the manager writes through the agent.
func ReadAdmission(dir string) Admission {
	data, err := os.ReadFile(filepath.Join(dir, "admit-until"))
	if err != nil {
		return Held
	}
	deadline, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	switch {
	case err != nil:
		return Held
	case deadline == -1:
		return Native
	case time.Now().Unix() < deadline:
		return Leased
	}
	return Held
}

func Admitted(dir string) bool { return ReadAdmission(dir) != Held }

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

// Publish writes under a hidden unique name, flushes and then renames. It
// never accepts a symlink output, and a missing NAS mount cannot receive data.
func Publish(ctx context.Context, source, root, folder, base string, limit int64, mountOK func() bool) (string, error) {
	info, err := os.Lstat(source)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > limit {
		return "", errors.New("processing produced no valid bounded media file")
	}
	dir := filepath.Join(root, folder)
	if err := publicationDir(dir, mountOK); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, base)
	temp := filepath.Join(dir, incomingPrefix+base)
	if err := copyMedia(ctx, source, temp, info, limit); err != nil {
		return "", err
	}
	defer os.Remove(temp)
	if err := publishRename(temp, dest, mountOK); err != nil {
		return "", err
	}
	return filepath.Join(folder, base), nil
}

// PublishFolder copies a job into a hidden folder on the share before a single rename.
func PublishFolder(ctx context.Context, source, root, folder, base string, files []string, limit int64, mountOK func() bool) (string, error) {
	dir := filepath.Join(root, folder)
	if err := publicationDir(dir, mountOK); err != nil {
		return "", err
	}
	temp, err := os.MkdirTemp(dir, incomingPrefix+base+"-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	media := make([]MediaFile, len(files))
	for i, name := range files {
		media[i] = MediaFile{Source: name, Name: name}
	}
	if err := copyAlbum(ctx, source, temp, media, limit); err != nil {
		return "", err
	}
	if err := shareMode(temp); err != nil {
		return "", err
	}
	if err := publishRename(temp, filepath.Join(dir, base), mountOK); err != nil {
		return "", err
	}
	return filepath.Join(folder, base), nil
}

// shareMode opens the hidden folder from MkdirTemp's 0700 to 0775. A CIFS
// share mounted with dir_mode=0775 already shows that mode, and refuses a
// chmod from a user that does not own it, so leave it alone there.
func shareMode(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm() == 0775 {
		return nil
	}
	return os.Chmod(dir, 0775)
}

func publicationDir(dir string, mountOK func() bool) error {
	if !mountOK() {
		return errors.New("output share is unavailable; nothing was published")
	}
	// Check the existing ancestor before MkdirAll can follow a symlink.
	for current := dir; ; current = filepath.Dir(current) {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			if resolved != current {
				return errors.New("output must not be a symbolic link")
			}
			break
		}
		if !os.IsNotExist(err) || filepath.Dir(current) == current {
			return errors.New("could not resolve the output folder")
		}
	}
	if err := os.MkdirAll(dir, 0775); err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return errors.New("output must not be a symbolic link")
	}
	return nil
}

func copyMedia(ctx context.Context, source, temp string, info os.FileInfo, limit int64) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	opened, err := input.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return errors.New("processed file changed before publication")
	}
	out, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0664)
	if err != nil {
		return err
	}
	written, err := io.Copy(out, contextReader{ctx, io.LimitReader(input, limit+1)})
	if err == nil && written != info.Size() {
		err = errors.New("processed file changed during publication")
	}
	if err == nil {
		err = out.Sync()
	}
	if err := errors.Join(err, out.Close()); err != nil {
		os.Remove(temp)
		return err
	}
	return nil
}

func publishRename(temp, dest string, mountOK func() bool) error {
	if !mountOK() {
		return errors.New("output share disappeared before publication")
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		return errors.New("destination already exists")
	}
	return os.Rename(temp, dest)
}

func Copy(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	return io.Copy(dst, contextReader{ctx, src})
}
