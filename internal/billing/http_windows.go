//go:build windows

package billing

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// WinHTTP constants from <winhttp.h>. Calling winhttp.dll lazily keeps
// ws2_32.dll, net, and crypto/tls out of the foreground bar and title frames.
const (
	winhttpAccessTypeDefaultProxy   = 0
	winhttpAccessTypeNoProxy        = 1
	winhttpAccessTypeNamedProxy     = 3
	winhttpAccessTypeAutomaticProxy = 4

	winhttpFlagSecure = 0x00800000

	winhttpOptionRedirectPolicy      = 88
	winhttpOptionRedirectPolicyNever = 0

	winhttpAddReqFlagAdd     = 0x20000000
	winhttpAddReqFlagReplace = 0x80000000

	winhttpQueryStatusCode = 19
	winhttpQueryFlagNumber = 0x20000000
)

var (
	winhttpDLL              = syscall.NewLazyDLL("winhttp.dll")
	procWinHttpOpen         = winhttpDLL.NewProc("WinHttpOpen")
	procWinHttpSetTimeouts  = winhttpDLL.NewProc("WinHttpSetTimeouts")
	procWinHttpConnect      = winhttpDLL.NewProc("WinHttpConnect")
	procWinHttpOpenRequest  = winhttpDLL.NewProc("WinHttpOpenRequest")
	procWinHttpSetOption    = winhttpDLL.NewProc("WinHttpSetOption")
	procWinHttpAddHeaders   = winhttpDLL.NewProc("WinHttpAddRequestHeaders")
	procWinHttpSendRequest  = winhttpDLL.NewProc("WinHttpSendRequest")
	procWinHttpReceiveResp  = winhttpDLL.NewProc("WinHttpReceiveResponse")
	procWinHttpQueryHeaders = winhttpDLL.NewProc("WinHttpQueryHeaders")
	procWinHttpReadData     = winhttpDLL.NewProc("WinHttpReadData")
	procWinHttpCloseHandle  = winhttpDLL.NewProc("WinHttpCloseHandle")
)

func doRequest(ctx context.Context, method, endpoint string, headers map[string]string, body []byte) (int, []byte, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return 0, nil, err
	}
	host := u.Hostname()
	if host == "" {
		return 0, nil, fmt.Errorf("missing host in %q", endpoint)
	}
	scheme := strings.ToLower(u.Scheme)
	var port uint16
	switch scheme {
	case "https":
		port = 443
	case "http":
		port = 80
	default:
		return 0, nil, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil {
			return 0, nil, err
		}
		port = uint16(n)
	}

	ua := headers["User-Agent"]
	if ua == "" {
		ua = "statusline"
	}
	uaPtr, err := syscall.UTF16PtrFromString(ua)
	if err != nil {
		return 0, nil, err
	}

	hSession, err := openWinHTTPSession(uaPtr, scheme, host)
	if err != nil {
		return 0, nil, err
	}
	defer procWinHttpCloseHandle.Call(hSession)

	timeoutMS := int32(requestTimeout.Milliseconds())
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl)
		if rem <= 0 {
			return 0, nil, context.DeadlineExceeded
		}
		timeoutMS = int32(rem.Milliseconds())
		if timeoutMS < 1 {
			timeoutMS = 1
		}
	}
	_, _, _ = procWinHttpSetTimeouts.Call(hSession, uintptr(timeoutMS), uintptr(timeoutMS), uintptr(timeoutMS), uintptr(timeoutMS))

	hostPtr, err := syscall.UTF16PtrFromString(host)
	if err != nil {
		return 0, nil, err
	}
	hConn, _, callErr := procWinHttpConnect.Call(hSession, uintptr(unsafe.Pointer(hostPtr)), uintptr(port), 0)
	if hConn == 0 {
		return 0, nil, fmt.Errorf("WinHttpConnect: %w", callErr)
	}
	defer procWinHttpCloseHandle.Call(hConn)

	methodPtr, err := syscall.UTF16PtrFromString(method)
	if err != nil {
		return 0, nil, err
	}
	uri := u.RequestURI()
	if uri == "" {
		uri = "/"
	}
	uriPtr, err := syscall.UTF16PtrFromString(uri)
	if err != nil {
		return 0, nil, err
	}
	var flags uintptr
	if scheme == "https" {
		flags = winhttpFlagSecure
	}
	hReq, _, callErr := procWinHttpOpenRequest.Call(
		hConn,
		uintptr(unsafe.Pointer(methodPtr)),
		uintptr(unsafe.Pointer(uriPtr)),
		0, 0, 0, flags,
	)
	if hReq == 0 {
		return 0, nil, fmt.Errorf("WinHttpOpenRequest: %w", callErr)
	}
	defer procWinHttpCloseHandle.Call(hReq)

	// Never follow redirects: bearer tokens must only go to the constructed URL.
	policy := uint32(winhttpOptionRedirectPolicyNever)
	okRet, _, callErr := procWinHttpSetOption.Call(
		hReq,
		winhttpOptionRedirectPolicy,
		uintptr(unsafe.Pointer(&policy)),
		4,
	)
	if okRet == 0 {
		return 0, nil, fmt.Errorf("WinHttpSetOption(redirect): %w", callErr)
	}

	if len(headers) > 0 {
		var hb strings.Builder
		for k, v := range headers {
			if strings.ContainsAny(k, "\r\n") || strings.ContainsAny(v, "\r\n") {
				return 0, nil, fmt.Errorf("invalid header %q", k)
			}
			hb.WriteString(k)
			hb.WriteString(": ")
			hb.WriteString(v)
			hb.WriteString("\r\n")
		}
		hdrPtr, err := syscall.UTF16PtrFromString(hb.String())
		if err != nil {
			return 0, nil, err
		}
		okRet, _, callErr = procWinHttpAddHeaders.Call(
			hReq,
			uintptr(unsafe.Pointer(hdrPtr)),
			uintptr(^uint32(0)),
			winhttpAddReqFlagAdd|winhttpAddReqFlagReplace,
		)
		if okRet == 0 {
			return 0, nil, fmt.Errorf("WinHttpAddRequestHeaders: %w", callErr)
		}
	}

	var bodyPtr uintptr
	var bodyLen uintptr
	if len(body) > 0 {
		bodyPtr = uintptr(unsafe.Pointer(&body[0]))
		bodyLen = uintptr(len(body))
	}
	okRet, _, callErr = procWinHttpSendRequest.Call(hReq, 0, 0, bodyPtr, bodyLen, bodyLen, 0)
	runtime.KeepAlive(body)
	if okRet == 0 {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, fmt.Errorf("WinHttpSendRequest: %w", callErr)
	}

	okRet, _, callErr = procWinHttpReceiveResp.Call(hReq, 0)
	if okRet == 0 {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, fmt.Errorf("WinHttpReceiveResponse: %w", callErr)
	}

	var status uint32
	statusSize := uint32(4)
	okRet, _, callErr = procWinHttpQueryHeaders.Call(
		hReq,
		winhttpQueryStatusCode|winhttpQueryFlagNumber,
		0,
		uintptr(unsafe.Pointer(&status)),
		uintptr(unsafe.Pointer(&statusSize)),
		0,
	)
	if okRet == 0 {
		return 0, nil, fmt.Errorf("WinHttpQueryHeaders: %w", callErr)
	}

	var out []byte
	chunk := make([]byte, 16*1024)
	for len(out) < maxBody {
		if err := ctx.Err(); err != nil {
			return 0, nil, err
		}
		want := maxBody - len(out)
		if want > len(chunk) {
			want = len(chunk)
		}
		var read uint32
		okRet, _, callErr = procWinHttpReadData.Call(
			hReq,
			uintptr(unsafe.Pointer(&chunk[0])),
			uintptr(uint32(want)),
			uintptr(unsafe.Pointer(&read)),
		)
		if okRet == 0 {
			return 0, nil, fmt.Errorf("WinHttpReadData: %w", callErr)
		}
		if read == 0 {
			break
		}
		out = append(out, chunk[:read]...)
	}
	return int(status), out, nil
}

func openWinHTTPSession(uaPtr *uint16, scheme, host string) (uintptr, error) {
	if isLoopbackHost(host) {
		h, _, err := procWinHttpOpen.Call(uintptr(unsafe.Pointer(uaPtr)), winhttpAccessTypeNoProxy, 0, 0, 0)
		if h == 0 {
			return 0, fmt.Errorf("WinHttpOpen: %w", err)
		}
		return h, nil
	}
	if proxy := proxyFromEnv(scheme, host); proxy != "" {
		pPtr, err := syscall.UTF16PtrFromString(proxy)
		if err == nil {
			h, _, callErr := procWinHttpOpen.Call(
				uintptr(unsafe.Pointer(uaPtr)),
				winhttpAccessTypeNamedProxy,
				uintptr(unsafe.Pointer(pPtr)),
				0, 0,
			)
			if h != 0 {
				return h, nil
			}
			_ = callErr
		}
	}
	h, _, err := procWinHttpOpen.Call(uintptr(unsafe.Pointer(uaPtr)), winhttpAccessTypeAutomaticProxy, 0, 0, 0)
	if h == 0 {
		h, _, err = procWinHttpOpen.Call(uintptr(unsafe.Pointer(uaPtr)), winhttpAccessTypeDefaultProxy, 0, 0, 0)
	}
	if h == 0 {
		return 0, fmt.Errorf("WinHttpOpen: %w", err)
	}
	return h, nil
}

func isLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")
}

func proxyFromEnv(scheme, host string) string {
	if noProxyMatches(host, firstNonEmptyEnv("NO_PROXY", "no_proxy")) {
		return ""
	}
	var raw string
	if scheme == "https" {
		raw = firstNonEmptyEnv("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy")
	} else {
		raw = firstNonEmptyEnv("HTTP_PROXY", "http_proxy")
	}
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}

func firstNonEmptyEnv(names ...string) string {
	for _, n := range names {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v
		}
	}
	return ""
}

func noProxyMatches(host, noProxy string) bool {
	if noProxy == "" {
		return false
	}
	for _, entry := range strings.Split(noProxy, ",") {
		e := strings.TrimSpace(entry)
		if e == "" {
			continue
		}
		if e == "*" {
			return true
		}
		if i := strings.IndexByte(e, ':'); i >= 0 {
			e = e[:i]
		}
		e = strings.TrimPrefix(e, ".")
		if strings.EqualFold(host, e) || strings.HasSuffix(strings.ToLower(host), "."+strings.ToLower(e)) {
			return true
		}
	}
	return false
}
