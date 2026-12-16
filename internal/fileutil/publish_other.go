//go:build !linux && !darwin

package fileutil

import (
	"errors"
	"os"
)

func renameSiblingExclusive(*os.Root, string, string) error {
	return errors.ErrUnsupported
}
