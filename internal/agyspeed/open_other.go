//go:build !windows

package agyspeed

import "os"

func openReadShared(path string) (*os.File, error) {
	return os.Open(path)
}
