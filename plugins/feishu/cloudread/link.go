package cloudread

import (
	"net/url"
	"regexp"
	"strings"
)

const TokenPattern = `[A-Za-z0-9_-]+`

var (
	tokenPattern = regexp.MustCompile(`^` + TokenPattern + `$`)
	hostLabel    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

type Link struct {
	Kind  string
	Token string
}

func IsDocumentSubdomain(host string) bool {
	for _, domain := range []string{"feishu.cn", "larksuite.com", "larkoffice.com"} {
		if strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

// ParseLink accepts either a complete document URL or a typed document token.
func ParseLink(rawURL, kind, token string) (Link, bool) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return Link{Kind: kind, Token: token}, validKind(kind) && validToken(token)
	}
	if kind != "" || token != "" || len(rawURL) > 4096 {
		return Link{}, false
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil ||
		u.Opaque != "" || u.Host != u.Hostname() || u.RawPath != "" {
		return Link{}, false
	}
	host := strings.ToLower(u.Hostname())
	for _, label := range strings.Split(host, ".") {
		if !hostLabel.MatchString(label) {
			return Link{}, false
		}
	}
	switch host {
	case "feishu.cn", "larksuite.com", "larkoffice.com":
	default:
		if !IsDocumentSubdomain(host) {
			return Link{}, false
		}
	}
	route, id, ok := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	if !ok || !validKind(route) || !validToken(id) {
		return Link{}, false
	}
	return Link{Kind: route, Token: id}, true
}

func validKind(kind string) bool {
	return kind == "wiki" || kind == "docx"
}

func validToken(token string) bool {
	return len(token) <= 256 && tokenPattern.MatchString(token)
}
