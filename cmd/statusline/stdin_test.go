package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"
)

func TestReadPayloadComplete(t *testing.T) {
	payload := `{"hook_event_name":"Status","session_id":"s1","cwd":"/x"}`
	got := readPayload(strings.NewReader(payload), 200*time.Millisecond)
	if string(got) != payload {
		t.Fatalf("payload 读取不完整: %q", string(got))
	}
}

// TestReadPayloadDeadline: 宿主不关管道时，读必须有界返回，且带回已到达的字节。
func TestReadPayloadDeadline(t *testing.T) {
	pr, pw := io.Pipe()
	go func() {
		pw.Write([]byte(`{"cwd":"/x"`))
		// 故意不 Close：模拟宿主保持写端不放。
	}()

	start := time.Now()
	got := readPayload(pr, 100*time.Millisecond)
	elapsed := time.Since(start)

	if elapsed > time.Second {
		t.Fatalf("读取必须有界, 耗时 %v", elapsed)
	}
	if !bytes.Contains(got, []byte("/x")) {
		t.Fatalf("超时也应带回到达的字节, got %q", string(got))
	}
	pr.Close()
}

func TestReadPayloadCapsRunawayInput(t *testing.T) {
	big := bytes.Repeat([]byte("a"), maxPayloadBytes+1024)
	got := readPayload(bytes.NewReader(big), time.Second)
	if len(got) != maxPayloadBytes {
		t.Fatalf("必须截断到上限, got %d", len(got))
	}
}
