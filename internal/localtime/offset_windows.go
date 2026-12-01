//go:build windows

package localtime

import (
	"syscall"
	"unsafe"
)

// timeZoneInformation mirrors TIME_ZONE_INFORMATION. Only Bias and the two
// daylight fields are read; the names and transition dates are not needed
// because the API reports the rule currently in effect through its return value.
type timeZoneInformation struct {
	Bias         int32
	StandardName [32]uint16
	StandardDate [16]uint16
	StandardBias int32
	DaylightName [32]uint16
	DaylightDate [16]uint16
	DaylightBias int32
}

var (
	kernel32              = syscall.NewLazyDLL("kernel32.dll")
	procGetTimeZoneInfoFn = kernel32.NewProc("GetTimeZoneInformation")
)

const (
	timeZoneIDStandard = 1
	timeZoneIDDaylight = 2
)

// currentOffset asks Windows for the bias in effect right now.
func currentOffset() int {
	var info timeZoneInformation
	ret, _, _ := procGetTimeZoneInfoFn.Call(uintptr(unsafe.Pointer(&info)))
	bias := info.Bias
	switch ret {
	case timeZoneIDDaylight:
		bias += info.DaylightBias
	case timeZoneIDStandard:
		bias += info.StandardBias
	}
	// Bias is minutes west of UTC; the offset we want is east-positive.
	return int(-bias) * 60
}
