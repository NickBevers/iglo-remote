//go:build !linux && !darwin

package worker

import "errors"

func renameExclusive(_, _ string) error {
	return errors.New("exclusive rename is unavailable on this system")
}
