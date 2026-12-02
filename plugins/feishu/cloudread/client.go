package cloudread

import (
	"context"
	"encoding/json"
	"net/http"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkdocx "github.com/larksuite/oapi-sdk-go/v3/service/docx/v1"
	larkwiki "github.com/larksuite/oapi-sdk-go/v3/service/wiki/v2"
)

// NewReader chooses the API origin from the configured channel brand.
// Document URLs never control requests.
func NewReader(appID, appSecret, brand string) Reader {
	baseURL := "https://open.feishu.cn"
	if brand == "lark" {
		baseURL = "https://open.larksuite.com"
	}
	return newReader(appID, appSecret, baseURL)
}

func newReader(appID, appSecret, baseURL string) Reader {
	client := documentHTTPClient{client: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	config := &larkcore.Config{
		BaseUrl:    baseURL,
		AppId:      appID,
		AppSecret:  appSecret,
		AppType:    larkcore.AppTypeSelfBuilt,
		Logger:     silentLogger{},
		HttpClient: client,
	}
	larkcore.NewSerialization(config)
	reader := FromServices(larkwiki.New(config), larkdocx.New(config))
	reader.mediaClient = client
	reader.baseURL = baseURL
	reader.tenantToken = func(ctx context.Context) (string, error) {
		return requestTenantToken(ctx, config, appID, appSecret)
	}
	return reader
}

// Use the SDK token exchange without its process-wide cache. The token is
// scoped to this read and cannot be reused across channel instances or brands.
func requestTenantToken(ctx context.Context, config *larkcore.Config, appID, appSecret string) (string, error) {
	response, err := larkcore.Request(ctx, &larkcore.ApiReq{
		HttpMethod: http.MethodPost,
		ApiPath:    larkcore.TenantAccessTokenInternalUrlPath,
		Body:       &larkcore.SelfBuiltAppAccessTokenReq{AppID: appID, AppSecret: appSecret},
	}, config)
	if err != nil {
		return "", readError{cause: err}
	}
	var token larkcore.TenantAccessTokenResp
	if err := json.Unmarshal(response.RawBody, &token); err != nil {
		return "", readError{cause: err}
	}
	if !token.Success() || token.TenantAccessToken == "" {
		return "", readError{code: token.Code, status: response.StatusCode}
	}
	return token.TenantAccessToken, nil
}

// The SDK can include request URLs and upstream errors in logs. Keep this
// client's logs silent, including when the token exchange fails.
type silentLogger struct{}

func (silentLogger) Debug(_ context.Context, _ ...any) {}
func (silentLogger) Info(_ context.Context, _ ...any)  {}
func (silentLogger) Warn(_ context.Context, _ ...any)  {}
func (silentLogger) Error(_ context.Context, _ ...any) {}

type documentHTTPClient struct {
	client *http.Client
}

func (c documentHTTPClient) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, 16<<20)
	return resp, nil
}

func (c documentHTTPClient) do(req *http.Request) (*http.Response, error) {
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		var envelope struct {
			Code int `json:"code"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 64<<10)).Decode(&envelope)
		return nil, readError{code: envelope.Code, status: resp.StatusCode}
	}
	return resp, nil
}
