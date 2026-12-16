package fileutil

import (
	"os"

	"golang.org/x/sys/unix"
)

func renameSiblingExclusive(parent *os.Root, source, target string) error {
	dir, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	return unix.Renameat2(fd, source, fd, target, unix.RENAME_NOREPLACE)
}
