package agent

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/hughcube/statusline/internal/pathx"
)

// BillingSource is one credential + endpoint pair an agent can offer to the
// billing layer. Only official endpoints are ever returned.
type BillingSource struct {
	Provider string
	Token    string
	BaseURL  string
	// UID is the account identity when the credential names one (a CodeBuddy
	// JWT carries it in the sub claim). The cache is keyed by it so a token
	// rotation never orphans the snapshot or mixes two accounts.
	UID string
	// Account is the display name carried by the credential itself.
	Account string
	// Origin says where the credential came from, for --debug and diag. It
	// never contains the credential itself.
	Origin string
}

// Billable is an optional adapter capability: a CLI that can discover a
// metered API credential from its own environment or settings.
//
// Discovery is deliberately separated from rendering: the billing package
// performs all network and cache work, adapters only answer "is this DeepSeek,
// and which key is in use".
type Billable interface {
	BillingSources() []BillingSource
}

const (
	deepSeekHost    = "api.deepseek.com"
	deepSeekBaseURL = "https://api.deepseek.com"

	workBuddyHost    = "www.workbuddy.cn"
	workBuddyBaseURL = "https://www.workbuddy.cn"
)

// IsOfficialDeepSeekURL reports whether raw is an HTTPS URL on the official
// DeepSeek API host. A third-party relay whose host merely contains
// "deepseek.com" must never receive the account's official key, so the match is
// exact on the hostname (optionally port 443) and rejects userinfo.
func IsOfficialDeepSeekURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	if !strings.EqualFold(u.Hostname(), deepSeekHost) {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	return true
}

// IsOfficialWorkBuddyURL mirrors IsOfficialDeepSeekURL for the Tencent billing
// host that serves the CodeBuddy credits API.
func IsOfficialWorkBuddyURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	if !strings.EqualFold(u.Hostname(), workBuddyHost) {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	return true
}

// deepSeekFromAnthropicEnv reads the Anthropic-compatible environment that the
// launcher chain injects. The base URL must be the official host; otherwise
// the token belongs to some other provider and is left alone.
func deepSeekFromAnthropicEnv(prefix string) []BillingSource {
	if !IsOfficialDeepSeekURL(os.Getenv("ANTHROPIC_BASE_URL")) {
		return nil
	}
	token, name := firstEnv("ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY")
	if token == "" {
		return nil
	}
	return []BillingSource{{
		Provider: "deepseek",
		Token:    token,
		BaseURL:  deepSeekBaseURL,
		Origin:   prefix + ":env:" + name,
	}}
}

// firstEnv returns the first non-empty, trimmed environment value.
func firstEnv(names ...string) (value, name string) {
	for _, n := range names {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v, n
		}
	}
	return "", ""
}

type codexProviderCfg struct {
	id      string
	baseURL string
	envKey  string
}

// CodexBillingSources discovers official DeepSeek credentials configured in
// Codex's config.toml ([model_providers.<id>] with official base_url + env_key)
// and resolves the bearer token from the inherited process environment.
//
// When provider is non-empty, only that model provider is considered so an
// OpenAI session never displays another provider's DeepSeek balance. Relay
// endpoints are strictly rejected by IsOfficialDeepSeekURL.
func CodexBillingSources(provider string) []BillingSource {
	want := strings.ToLower(strings.TrimSpace(provider))
	defaultProv, providers := readCodexProviders()

	var ordered []codexProviderCfg
	if want != "" {
		for _, p := range providers {
			if strings.ToLower(p.id) == want {
				ordered = append(ordered, p)
				break
			}
		}
	} else {
		// Put top-level model_provider first when scanning for the background worker.
		for _, p := range providers {
			if defaultProv != "" && strings.EqualFold(p.id, defaultProv) {
				ordered = append(ordered, p)
			}
		}
		for _, p := range providers {
			if defaultProv == "" || !strings.EqualFold(p.id, defaultProv) {
				ordered = append(ordered, p)
			}
		}
	}

	var out []BillingSource
	seen := map[string]bool{}
	add := func(tok, origin string) {
		tok = strings.TrimSpace(tok)
		if tok == "" || seen[tok] {
			return
		}
		seen[tok] = true
		out = append(out, BillingSource{
			Provider: "deepseek",
			Token:    tok,
			BaseURL:  deepSeekBaseURL,
			Origin:   origin,
		})
	}

	for _, p := range ordered {
		if !IsOfficialDeepSeekURL(p.baseURL) || p.envKey == "" {
			continue
		}
		if tok := os.Getenv(p.envKey); tok != "" {
			add(tok, "codex:provider:"+p.id+":env:"+p.envKey)
		}
	}

	// Fallback to standard official DeepSeek env vars when no explicit provider
	// entry matched (or config.toml has none), but never when the requested
	// provider is explicitly configured with a non-official relay URL.
	if len(out) == 0 && (want == "" || want == "deepseek") {
		blockedByRelay := false
		for _, p := range ordered {
			if p.baseURL != "" && !IsOfficialDeepSeekURL(p.baseURL) {
				blockedByRelay = true
				break
			}
		}
		if !blockedByRelay {
			for _, pair := range [][2]string{
				{"DEEPSEEK_BASE_URL", "DEEPSEEK_API_KEY"},
				{"OPENAI_BASE_URL", "OPENAI_API_KEY"},
				{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN"},
				{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY"},
			} {
				if IsOfficialDeepSeekURL(os.Getenv(pair[0])) {
					if tok := os.Getenv(pair[1]); tok != "" {
						add(tok, "codex:env:"+pair[1])
					}
				}
			}
		}
	}
	return out
}

func codexConfigPath() string {
	if ch := strings.TrimSpace(os.Getenv("CODEX_HOME")); ch != "" {
		return filepath.Join(pathx.Native(ch), "config.toml")
	}
	home := os.Getenv("USERPROFILE")
	if home == "" {
		home = os.Getenv("HOME")
	}
	if home == "" {
		return ""
	}
	return filepath.Join(pathx.Native(home), ".codex", "config.toml")
}

func readCodexProviders() (defaultProvider string, providers []codexProviderCfg) {
	path := codexConfigPath()
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", nil
	}

	index := map[string]int{}
	inTop := true
	curIdx := -1
	for _, rawLine := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(stripTOMLComment(rawLine))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[[") {
			inTop = false
			curIdx = -1
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inTop = false
			hdr := strings.TrimSpace(line[1 : len(line)-1])
			id := parseModelProviderHeader(hdr)
			if id == "" {
				curIdx = -1
				continue
			}
			key := strings.ToLower(id)
			if i, ok := index[key]; ok {
				curIdx = i
			} else {
				curIdx = len(providers)
				index[key] = curIdx
				providers = append(providers, codexProviderCfg{id: id})
			}
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:eq])
		v, ok := unquoteTOMLString(strings.TrimSpace(line[eq+1:]))
		if !ok {
			continue
		}
		if inTop && k == "model_provider" {
			defaultProvider = v
			continue
		}
		if curIdx >= 0 {
			switch k {
			case "base_url":
				providers[curIdx].baseURL = v
			case "env_key":
				providers[curIdx].envKey = v
			}
		}
	}
	return defaultProvider, providers
}

func parseModelProviderHeader(hdr string) string {
	const prefix = "model_providers."
	if !strings.HasPrefix(hdr, prefix) {
		return ""
	}
	rest := strings.TrimSpace(hdr[len(prefix):])
	if rest == "" {
		return ""
	}
	switch rest[0] {
	case '"', '\'':
		q := rest[0]
		end := strings.IndexByte(rest[1:], q)
		if end < 0 || strings.TrimSpace(rest[2+end:]) != "" {
			return ""
		}
		return strings.TrimSpace(rest[1 : 1+end])
	default:
		if strings.ContainsRune(rest, '.') {
			return ""
		}
		return rest
	}
}

func unquoteTOMLString(s string) (string, bool) {
	if len(s) < 2 {
		return "", false
	}
	if s[0] == '\'' && s[len(s)-1] == '\'' {
		return s[1 : len(s)-1], true
	}
	if s[0] == '"' && s[len(s)-1] == '"' {
		var b strings.Builder
		b.Grow(len(s) - 2)
		for i := 1; i < len(s)-1; i++ {
			if s[i] == '\\' && i+1 < len(s)-1 {
				i++
				switch s[i] {
				case 'n':
					b.WriteByte('\n')
				case 't':
					b.WriteByte('\t')
				case 'r':
					b.WriteByte('\r')
				default:
					b.WriteByte(s[i])
				}
				continue
			}
			b.WriteByte(s[i])
		}
		return b.String(), true
	}
	return "", false
}

func stripTOMLComment(line string) string {
	inDouble, inSingle, esc := false, false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inDouble {
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return line[:i]
		}
	}
	return line
}
