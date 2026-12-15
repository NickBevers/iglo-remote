package worker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPublishNamedCapsCollisions(t *testing.T) {
	source, library := namedFixture(t)
	folder := filepath.Join("audio", "Artist")
	path := filepath.Join(library, folder)
	if err := os.MkdirAll(path, 0775); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 100; i++ {
		name := "Track.flac"
		if i > 1 {
			name = fmt.Sprintf("Track (%d).flac", i)
		}
		if err := os.WriteFile(filepath.Join(path, name), []byte("existing"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := PublishNamed(t.Context(), source, library, folder, "Track", ".flac", []MediaFile{{"track", "track"}}, 100,
		func() bool { return true }, func(rename func() error) error { return rename() })
	if got != "" || err == nil || err.Error() != "could not find an available output name" {
		t.Fatalf("publication bypassed the cap: %q, %v", got, err)
	}
	files, err := os.ReadDir(path)
	if err != nil || len(files) != 100 {
		t.Fatal(files, err)
	}
	for _, entry := range files {
		raw, err := os.ReadFile(filepath.Join(path, entry.Name()))
		if err != nil || string(raw) != "existing" {
			t.Fatal("collision replaced media or left staging files", entry.Name(), err)
		}
	}
}

func TestPublishNamedCleansOnlyFoldersItCreated(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprint(existing), func(t *testing.T) {
			source, library := namedFixture(t)
			folder := filepath.Join("audio", "Artist")
			path := filepath.Join(library, folder)
			if existing {
				if err := os.MkdirAll(path, 0775); err != nil {
					t.Fatal(err)
				}
			}
			failed := errors.New("publication failed")
			_, err := PublishNamed(t.Context(), source, library, folder, "Album", "", []MediaFile{{"track", "01 Track.flac"}}, 100,
				func() bool { return true }, func(func() error) error { return failed })
			if !errors.Is(err, failed) {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(path)
			if existing && (err != nil || len(entries) != 0) || !existing && !os.IsNotExist(err) {
				t.Fatal("unexpected output after failed publish", entries, err)
			}
		})
	}
}

func TestPublishNamedKeepsAReplacementDirectory(t *testing.T) {
	source, library := namedFixture(t)
	folder := filepath.Join("audio", "Artist")
	dir := filepath.Join(library, folder)
	failed := errors.New("publication failed")
	_, err := PublishNamed(t.Context(), source, library, folder, "Album", "", []MediaFile{{"track", "01 Track.flac"}}, 100,
		func() bool { return true }, func(func() error) error {
			if err := os.Rename(dir, filepath.Join(library, "audio", "Previous Artist")); err != nil {
				return err
			}
			if err := os.Mkdir(dir, 0775); err != nil {
				return err
			}
			return failed
		})
	if !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatal("publication removed the replacement folder", err)
	}
}

func TestSweepIncoming(t *testing.T) {
	library := t.TempDir()
	old := time.Now().Add(-48 * time.Hour)
	cutoff := old.Add(24 * time.Hour)
	obsolete := []string{"audio/.iglo-incoming-legacy", "audio/Artist/.iglo-incoming-album", "videos/Artist/.iglo-incoming-video"}
	untouched := []string{
		"audio/Artist/.iglo-incoming-new",
		"audio/Artist/Published/.iglo-incoming-nested",
		"audio/Artist/.other-hidden-folder",
		"other/.iglo-incoming-old",
	}
	for _, folder := range append(append([]string{}, obsolete...), untouched...) {
		path := filepath.Join(library, folder)
		if err := os.MkdirAll(path, 0775); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "track"), []byte("track"), 0600); err != nil {
			t.Fatal(err)
		}
		if filepath.Base(path) != ".iglo-incoming-new" {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	link := filepath.Join(library, "audio", ".iglo-incoming-link")
	target := filepath.Join(library, untouched[3])
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(library, "audio", ".iglo-incoming-file")
	if err := os.WriteFile(file, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	count, err := SweepIncoming(t.Context(), library, cutoff, "audio", "videos")
	if err != nil || count != len(obsolete) {
		t.Fatal(count, err)
	}
	for _, folder := range obsolete {
		if _, err := os.Lstat(filepath.Join(library, folder)); !os.IsNotExist(err) {
			t.Fatal("old publication folder remains", folder, err)
		}
	}
	for _, path := range append(untouched, "audio/.iglo-incoming-link", "audio/.iglo-incoming-file") {
		if _, err := os.Lstat(filepath.Join(library, path)); err != nil {
			t.Fatal("removed unrelated path", path, err)
		}
	}
}

func namedFixture(t *testing.T) (string, string) {
	t.Helper()
	source, library := t.TempDir(), t.TempDir()
	library, err := filepath.EvalSymlinks(library)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "track"), []byte("incoming"), 0600); err != nil {
		t.Fatal(err)
	}
	return source, library
}
