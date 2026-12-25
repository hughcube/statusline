//go:build !windows

package billing

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func doRequest(ctx context.Context, method, endpoint string, headers map[string]string, body []byte) (int, []byte, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	if strings.ContainsAny(endpoint, "\r\n") || strings.ContainsAny(method, "\r\n") {
		return 0, nil, fmt.Errorf("invalid request target")
	}

	var cfg strings.Builder
	cfg.WriteString(`url = "`)
	cfg.WriteString(escapeCurlString(endpoint))
	cfg.WriteString("\"\n")
	cfg.WriteString(`request = "`)
	cfg.WriteString(escapeCurlString(method))
	cfg.WriteString("\"\n")
	for k, v := range headers {
		if strings.ContainsAny(k, "\r\n") || strings.ContainsAny(v, "\r\n") {
			return 0, nil, fmt.Errorf("invalid header %q", k)
		}
		cfg.WriteString(`header = "`)
		cfg.WriteString(escapeCurlString(k + ": " + v))
		cfg.WriteString("\"\n")
	}

	timeout := requestTimeout
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl)
		if rem <= 0 {
			return 0, nil, context.DeadlineExceeded
		}
		timeout = rem
	}
	maxTime := strconv.FormatFloat(timeout.Seconds(), 'f', 3, 64)

	args := []string{
		"-q",
		"-sS",
		"--max-redirs", "0",
		"--max-filesize", strconv.Itoa(maxBody),
		"--max-time", maxTime,
		"-o", "-",
		"-w", "\n%{http_code}",
	}

	var cfgW *os.File
	var cfgR *os.File
	if len(body) > 0 {
		var err error
		cfgR, cfgW, err = os.Pipe()
		if err != nil {
			return 0, nil, err
		}
		defer cfgR.Close()
		args = append(args, "--config", "/dev/fd/3", "--data-binary", "@-")
	} else {
		args = append(args, "--config", "-")
	}

	cmd := exec.CommandContext(ctx, "curl", args...)
	if len(body) > 0 {
		cmd.Stdin = bytes.NewReader(body)
		cmd.ExtraFiles = []*os.File{cfgR}
		go func() {
			_, _ = cfgW.WriteString(cfg.String())
			_ = cfgW.Close()
		}()
	} else {
		cmd.Stdin = strings.NewReader(cfg.String())
	}

	stdout := &cappedTailWriter{maxBody: maxBody}
	var stderr bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return 0, nil, err
		}
		return 0, nil, fmt.Errorf("%w: %s", err, msg)
	}

	out := stdout.Bytes()
	idx := bytes.LastIndexByte(out, '\n')
	if idx < 0 {
		return 0, nil, fmt.Errorf("curl returned malformed status")
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(out[idx+1:])))
	if err != nil {
		return 0, nil, fmt.Errorf("curl status: %w", err)
	}
	respBody := out[:idx]
	if len(respBody) > maxBody {
		respBody = respBody[:maxBody]
	}
	return code, respBody, nil
}

// cappedTailWriter bounds memory for chunked responses (which bypass curl's
// --max-filesize check) while still preserving the trailing "\n<code>" line
// emitted by -w "\n%{http_code}". head reserves extra slack above maxBody so a
// legal body near maxBody never lets the "\n<code>" suffix bleed into respBody.
type cappedTailWriter struct {
	maxBody int
	head    bytes.Buffer
	tail    []byte
	capped  bool
}

const (
	tailKeepBytes = 64
	headSlack     = 16
)

func (w *cappedTailWriter) Write(p []byte) (int, error) {
	n := len(p)
	if !w.capped {
		capLimit := w.maxBody + headSlack
		room := capLimit - w.head.Len()
		if n <= room {
			w.head.Write(p)
			return n, nil
		}
		if room > 0 {
			w.head.Write(p[:room])
		}
		w.capped = true
	}
	if len(p) >= tailKeepBytes {
		w.tail = append(w.tail[:0], p[len(p)-tailKeepBytes:]...)
	} else {
		w.tail = append(w.tail, p...)
		if len(w.tail) > tailKeepBytes {
			w.tail = append(w.tail[:0], w.tail[len(w.tail)-tailKeepBytes:]...)
		}
	}
	return n, nil
}

func (w *cappedTailWriter) Bytes() []byte {
	if !w.capped {
		return w.head.Bytes()
	}
	out := make([]byte, 0, w.head.Len()+len(w.tail))
	out = append(out, w.head.Bytes()...)
	out = append(out, w.tail...)
	return out
}

func escapeCurlString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return r.Replace(s)
}
