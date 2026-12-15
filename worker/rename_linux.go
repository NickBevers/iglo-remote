package worker

import "golang.org/x/sys/unix"

// Checked on the Music share on 2026-12-14 as iglo-music with CIFS vers=3.0.
// An existing file or folder returns EEXIST and stays in place. A free name works.
func renameExclusive(source, target string) error {
	return unix.Renameat2(unix.AT_FDCWD, source, unix.AT_FDCWD, target, unix.RENAME_NOREPLACE)
}
