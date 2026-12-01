//go:build !windows

package localtime

import "time"

// currentOffset is cheap on every non-Windows platform: there is no registry
// lookup behind the zone database.
func currentOffset() int {
	_, offset := time.Now().Zone()
	return offset
}
