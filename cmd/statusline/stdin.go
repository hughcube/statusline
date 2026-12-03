package main

import (
	"io"
	"sync"
	"time"
)

// maxPayloadBytes bounds what one frame may read from stdin. CodeBuddy's payload
// is a couple of kilobytes; the cap only exists so a wedged pipe cannot grow this
// process without limit.
const maxPayloadBytes = 8 << 20

// readPayload reads the host payload with a hard deadline.
//
// The host writes the JSON and closes the pipe, so the normal path is EOF in a
// few milliseconds. A host — or a shell wrapper — that keeps the write end open
// would otherwise block this process until the host's own status-line timeout
// fires and hides the bar, which is the one wait in this program with no bound of
// its own. Whatever arrived before the deadline is returned: a truncated payload
// still renders a partial line, and a partial line is still a line.
func readPayload(r io.Reader, within time.Duration) []byte {
	var (
		mu  sync.Mutex
		buf []byte
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		chunk := make([]byte, 32<<10)
		for {
			n, err := r.Read(chunk)
			if n > 0 {
				mu.Lock()
				if room := maxPayloadBytes - len(buf); room > 0 {
					if n > room {
						n = room
					}
					buf = append(buf, chunk[:n]...)
				}
				mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()

	if within <= 0 {
		<-done
	} else {
		timer := time.NewTimer(within)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		}
	}

	mu.Lock()
	defer mu.Unlock()
	return append([]byte(nil), buf...)
}
