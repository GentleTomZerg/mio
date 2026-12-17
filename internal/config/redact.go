package config

import (
	"net/url"
	"strings"
)

// RedactURL keeps only the URL scheme and host, removing userinfo, path,
// query and fragment because subscriptions often carry tokens in any of them.
func RedactURL(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "<redacted-url>"
	}
	var b strings.Builder
	b.WriteString(parsed.Scheme)
	b.WriteString("://")
	if parsed.User != nil {
		b.WriteString("<redacted>@")
	}
	b.WriteString(parsed.Host)
	if parsed.Path != "" && parsed.Path != "/" {
		b.WriteString("/<redacted>")
	} else if parsed.Path == "/" {
		b.WriteByte('/')
	}
	if parsed.RawQuery != "" {
		b.WriteString("?<redacted>")
	}
	if parsed.Fragment != "" {
		b.WriteString("#<redacted>")
	}
	return b.String()
}
