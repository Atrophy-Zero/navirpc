package cardurl

import (
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

func Render(pattern string, values map[string]string) (string, bool) {
	if badURLBytes(pattern) {
		return "", false
	}
	scheme, tail, ok := strings.Cut(pattern, "://")
	if !ok || !webScheme(scheme) {
		return "", false
	}
	i := strings.IndexAny(tail, "/?#")
	if i < 0 {
		i = len(tail)
	}
	if strings.ContainsAny(tail[:i], "{}") {
		return "", false
	}
	var out strings.Builder
	out.WriteString(pattern[:len(pattern)-len(tail)+i])
	query, value, fragment := false, false, false
	for s := tail[i:]; len(s) > 0; {
		c := s[0]
		s = s[1:]
		switch c {
		case '{':
			key, rest, closed := strings.Cut(s, "}")
			v := values[key]
			if !closed || v == "" || fragment || (query && !value) {
				return "", false
			}
			if query {
				out.WriteString(url.QueryEscape(v))
			} else {
				if v == "." || v == ".." {
					return "", false
				}
				out.WriteString(url.PathEscape(v))
			}
			s = rest
			continue
		case '}':
			return "", false
		case '%':
			// dont let a tag finish an escape that was broken in the pattern
			if len(s) < 2 || !hexDigit(s[0]) || !hexDigit(s[1]) {
				return "", false
			}
		case '#':
			fragment = true
		case '?':
			if !fragment && !query {
				query = true
			}
		case '&', ';':
			if query && !fragment {
				value = false
			}
		case '=':
			if query && !fragment {
				value = true
			}
		}
		out.WriteByte(c)
	}
	raw := out.String()
	if _, ok := ParseWeb(raw); !ok {
		return "", false
	}
	return raw, true
}

func RenderHTTPS(pattern string, values map[string]string) (string, bool) {
	scheme, _, _ := strings.Cut(pattern, "://")
	if !strings.EqualFold(scheme, "https") {
		return "", false
	}
	return Render(pattern, values)
}

func ParseWeb(raw string) (*url.URL, bool) {
	u, ok := ParseReference(raw)
	if !ok || !webScheme(u.Scheme) || u.Hostname() == "" {
		return nil, false
	}
	return u, true
}

func ParseReference(raw string) (*url.URL, bool) {
	if raw == "" || badURLBytes(raw) {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return nil, false
	}
	if strings.HasSuffix(u.Host, ":") {
		return nil, false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, false
		}
	}
	if _, err := url.QueryUnescape(u.RawQuery); err != nil {
		return nil, false
	}
	return u, true
}

func webScheme(s string) bool {
	return strings.EqualFold(s, "https") || strings.EqualFold(s, "http")
}

func badURLBytes(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return r == '\\' || unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

func hexDigit(b byte) bool {
	return '0' <= b && b <= '9' || 'a' <= b && b <= 'f' || 'A' <= b && b <= 'F'
}
