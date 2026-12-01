// Package localtime renders wall-clock time without initialising time.Local.
//
// The first resolution of time.Local inside a process costs 50-70ms on Windows:
// Go looks the zone up through the registry, and the filter driver makes that
// read expensive. Every status-line frame is a fresh process, so a single
// .Format on a local Time is enough to blow the host's budget and lose the line.
//
// The offset itself is cheap to obtain (GetTimeZoneInformation answers in about
// 2ms), so a frame adds it to a UTC time and formats that instead. The offset is
// resolved once per process and reflects the zone in effect *now*; a reset time
// that falls on the other side of a DST change can therefore be an hour off,
// twice a year.
package localtime

import (
	"sync"
	"time"
)

var (
	once   sync.Once
	offset int
)

// Offset returns the current UTC offset of this machine in seconds.
func Offset() int {
	once.Do(func() { offset = currentOffset() })
	return offset
}

// Format renders t at this machine's wall clock using layout.
func Format(t time.Time, layout string) string {
	return t.UTC().Add(time.Duration(Offset()) * time.Second).Format(layout)
}
