//go:build windows

package agyspeed

import (
	"os"
	"syscall"
)

// openReadShared opens path for read-only access with full Windows sharing
// flags (READ | WRITE | DELETE) so reading a live SQLite database or its WAL
// never blocks Antigravity from writing, checkpointing, or unlinking the WAL.
func openReadShared(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	const share = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, share, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}
