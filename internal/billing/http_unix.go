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

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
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

func escapeCurlString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return r.Replace(s)
}
