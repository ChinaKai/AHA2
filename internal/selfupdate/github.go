package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	repository      = "/ChinaKai/AHA2/releases"
	checksumName    = "SHA256SUMS"
	metadataLimit   = 8 << 20
	maxReleaseNotes = 64 << 10
)

type ClientFactory func(context.Context, *http.Client) (*http.Client, error)

type github struct {
	api, web string
	client   ClientFactory
}

type asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

type release struct {
	Tag         string     `json:"tag_name"`
	URL         string     `json:"html_url"`
	PublishedAt *time.Time `json:"published_at"`
	Assets      []asset    `json:"assets"`
	Notes       string     `json:"body"`
	Draft       bool       `json:"draft"`
}

func platformAsset(goos, arch string) string {
	switch goos + "/" + arch {
	case "windows/amd64":
		return "AHA2-Setup-User-x64.exe"
	case "linux/amd64", "linux/arm64":
		return "AHA2-linux-" + arch + ".tar.gz"
	case "darwin/amd64", "darwin/arm64":
		return "AHA2-macos-" + arch + ".tar.gz"
	}
	return ""
}

func (r release) asset(name string) asset {
	for _, a := range r.Assets {
		if a.Name == name {
			return a
		}
	}
	return asset{}
}

func sameOrigin(candidate *url.URL, origin string) bool {
	base, err := url.Parse(origin)
	return err == nil && candidate.User == nil && candidate.Scheme == base.Scheme &&
		strings.EqualFold(candidate.Host, base.Host)
}

func (g github) allowedDownload(u *url.URL) bool {
	if sameOrigin(u, g.web) {
		return true
	}
	if u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "objects.githubusercontent.com", "release-assets.githubusercontent.com", "github-releases.githubusercontent.com":
		return true
	}
	return false
}

// The initial URL must point to this repository, tag and named asset. Signed
// CDN redirects are accepted only after this check and only on official hosts.
func (g github) validAsset(tag string, a asset) bool {
	u, err := url.Parse(a.URL)
	return err == nil && sameOrigin(u, g.web) && u.RawQuery == "" && u.Fragment == "" &&
		u.Path == repository+"/download/"+tag+"/"+a.Name
}

func (g github) requestClient(ctx context.Context, timeout time.Duration, allowed func(*url.URL) bool) (*http.Client, error) {
	base := &http.Client{Timeout: timeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 8 || !allowed(req.URL) {
			return errors.New("GitHub 跳转地址不在允许范围内")
		}
		// GitHub CDN redirects contain signed query strings.
		req.Header.Del("Referer")
		return nil
	}}
	if g.client == nil {
		return base, nil
	}
	proxied, err := g.client(ctx, base)
	if err != nil {
		return nil, errors.New("无法初始化 AHA2 共享代理")
	}
	// External proxy mode constructs a new client and may discard policies
	// from base. The transport decides how to connect, not where it may go.
	client := *proxied
	client.CheckRedirect, client.Timeout = base.CheckRedirect, base.Timeout
	client.Jar = nil
	return &client, nil
}

func get(ctx context.Context, client *http.Client, endpoint, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.New("GitHub 请求地址无效")
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "AHA2-self-update")
	resp, err := client.Do(req)
	if err != nil {
		// net/url.Error includes the requested URL, possibly with a signed query.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, errors.New("无法连接 GitHub 或 GitHub 跳转地址不在允许范围内")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, githubStatus(resp.StatusCode)
	}
	return resp, nil
}

type githubStatus int

func (status githubStatus) Error() string { return fmt.Sprintf("GitHub HTTP %d", int(status)) }

func (g github) discover(ctx context.Context) (release, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	apiCtx, cancelAPI := context.WithTimeout(ctx, 7*time.Second)
	result, apiErr := g.latestAPI(apiCtx)
	cancelAPI()
	if apiErr == nil {
		return result, nil
	}
	result, webErr := g.latestWeb(ctx)
	if webErr != nil {
		return release{}, fmt.Errorf("检查 GitHub Release 失败（API：%v，网页：%v）", apiErr, webErr)
	}
	return result, nil
}

func (g github) latestAPI(ctx context.Context) (release, error) {
	client, err := g.requestClient(ctx, 15*time.Second, func(u *url.URL) bool {
		return sameOrigin(u, g.api) && u.Path == "/repos"+repository+"/latest"
	})
	if err != nil {
		return release{}, err
	}
	defer client.CloseIdleConnections()
	resp, err := get(ctx, client, g.api+"/repos"+repository+"/latest", "application/vnd.github+json")
	if err != nil {
		return release{}, err
	}
	defer resp.Body.Close()
	body, err := readBounded(resp.Body, metadataLimit)
	if err != nil {
		return release{}, err
	}
	var result release
	if err := json.Unmarshal(body, &result); err != nil || !validTag(result.Tag) {
		return release{}, errors.New("GitHub Release 版本数据无效")
	}
	link, err := url.Parse(result.URL)
	if err != nil || !sameOrigin(link, g.web) || link.Path != repository+"/tag/"+result.Tag ||
		link.RawQuery != "" || link.Fragment != "" {
		return release{}, errors.New("GitHub Release 页面地址无效")
	}
	result.Notes = boundNotes(result.Notes)
	for _, a := range result.Assets {
		if !g.validAsset(result.Tag, a) {
			return release{}, errors.New("GitHub Release 资产地址不在允许范围内")
		}
	}
	return result, nil
}

func validTag(tag string) bool {
	return len(tag) <= 128 && versionParts(tag) != nil
}

func (g github) latestWeb(ctx context.Context) (release, error) {
	client, err := g.requestClient(ctx, 15*time.Second, func(u *url.URL) bool {
		return sameOrigin(u, g.web) && strings.HasPrefix(u.Path, repository+"/")
	})
	if err != nil {
		return release{}, err
	}
	defer client.CloseIdleConnections()
	resp, err := get(ctx, client, g.web+repository+"/latest", "text/html")
	if err != nil {
		return release{}, err
	}
	tag := strings.TrimPrefix(resp.Request.URL.Path, repository+"/tag/")
	page, err := readBounded(resp.Body, metadataLimit)
	resp.Body.Close()
	if err != nil {
		return release{}, err
	}
	if !validTag(tag) || resp.Request.URL.Path != repository+"/tag/"+tag {
		return release{}, errors.New("无法从 GitHub Release 页面识别版本")
	}
	result := release{Tag: tag, URL: g.web + repository + "/tag/" + url.PathEscape(tag), Notes: webReleaseNotes(page)}
	scanHTML(page, "relative-time", "datetime", func(value string) {
		if published, err := time.Parse(time.RFC3339, value); err == nil && result.PublishedAt == nil {
			result.PublishedAt = &published
		}
	})
	resp, err = get(ctx, client, g.web+repository+"/expanded_assets/"+url.PathEscape(tag), "text/html")
	if err != nil {
		return release{}, err
	}
	defer resp.Body.Close()
	page, err = readBounded(resp.Body, metadataLimit)
	if err != nil {
		return release{}, err
	}
	scanHTML(page, "a", "href", func(value string) {
		link, err := url.Parse(value)
		if err != nil {
			return
		}
		resolved := resp.Request.URL.ResolveReference(link)
		a := asset{Name: path.Base(resolved.Path), URL: resolved.String()}
		if g.validAsset(tag, a) {
			result.Assets = append(result.Assets, a)
		}
	})
	return result, nil
}

func boundNotes(notes string) string {
	notes = strings.TrimSpace(notes)
	if len(notes) <= maxReleaseNotes {
		return notes
	}
	end := maxReleaseNotes
	for !utf8.RuneStart(notes[end]) {
		end--
	}
	return notes[:end] + "\n…"
}

func webReleaseNotes(page []byte) string {
	doc, err := html.Parse(strings.NewReader(string(page)))
	if err != nil {
		return ""
	}
	return notesFromHTML(doc)
}

func scanHTML(body []byte, element, attr string, visit func(string)) {
	tokens := html.NewTokenizer(strings.NewReader(string(body)))
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			return
		case html.StartTagToken, html.SelfClosingTagToken:
			tag := tokens.Token()
			if tag.Data == element {
				for _, item := range tag.Attr {
					if item.Key == attr {
						visit(item.Val)
					}
				}
			}
		}
	}
}

func readBounded(reader io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if int64(len(body)) > limit {
		return nil, errors.New("GitHub 响应超过大小限制")
	}
	return body, err
}
