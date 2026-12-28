package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type CredentialProvider func(context.Context) (string, error)

type Client struct {
	BaseURL     string
	DeviceID    string
	HTTP        *http.Client
	Credential  CredentialProvider
	retryWait   func(context.Context, time.Duration) error
	retryNow    func() time.Time
	retryJitter func(time.Duration) time.Duration
}

const (
	maxRetryAttempts  = 3
	initialRetryDelay = 250 * time.Millisecond
	maxRetryDelay     = 2 * time.Second
)

type PushRequest struct {
	Scope    string              `json:"scope"`
	DeviceID string              `json:"device_id"`
	Objects  []domain.SyncObject `json:"objects"`
}
type PushResponse struct {
	AckedKeys []string              `json:"acked_keys"`
	Conflicts []domain.SyncConflict `json:"conflicts,omitempty"`
}
type PullResponse struct {
	NativeUntil string              `json:"native_until,omitempty"`
	Objects     []domain.SyncObject `json:"objects"`
	Cursor      string              `json:"cursor"`
	HasMore     bool                `json:"has_more"`
}
type RegisterResponse struct {
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
	Token      string `json:"token"`
}

func (c *Client) Register(ctx context.Context, deviceName, code string) (RegisterResponse, error) {
	var response RegisterResponse
	err := c.do(ctx, http.MethodPost, "/v1/devices/register", map[string]string{"device_name": deviceName, "registration_code": code}, &response)
	return response, err
}

func (c *Client) RenameDevice(ctx context.Context, deviceName string) error {
	return c.do(ctx, http.MethodPatch, "/v1/devices/self", map[string]string{"device_name": deviceName}, nil)
}

func (c *Client) Push(ctx context.Context, request PushRequest) (PushResponse, error) {
	var response PushResponse
	err := c.do(ctx, http.MethodPost, "/v1/sync/push", request, &response)
	return response, err
}
func (c *Client) Pull(ctx context.Context, scope, cursor, deviceID string, limit int) (PullResponse, error) {
	return c.pull(ctx, scope, cursor, deviceID, limit, "")
}

func (c *Client) pull(ctx context.Context, scope, cursor, deviceID string, limit int, nativeUntil string) (PullResponse, error) {
	query := url.Values{"scope": {scope}, "cursor": {cursor}, "device_id": {deviceID}, "limit": {fmt.Sprint(limit)}}
	if nativeUntil != "" {
		query.Set("native_until", nativeUntil)
	}
	var response PullResponse
	err := c.do(ctx, http.MethodGet, "/v1/sync/pull?"+query.Encode(), nil, &response)
	return response, err
}

func (c *Client) do(ctx context.Context, method, path string, input, output any) error {
	base, err := url.Parse(c.BaseURL)
	if err != nil {
		return errors.New("invalid sync endpoint")
	}
	relative, err := url.Parse(path)
	if err != nil {
		return err
	}
	endpoint := base.ResolveReference(relative)
	var bodyData []byte
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		bodyData = data
	}
	credential := ""
	if c.Credential != nil {
		credential, err = c.Credential(ctx)
		if err != nil {
			return errors.New("load sync credential failed")
		}
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}

	for attempt := 0; ; attempt++ {
		var body io.Reader
		if bodyData != nil {
			body = bytes.NewReader(bodyData)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), body)
		if err != nil {
			return errors.New("invalid sync request")
		}
		req.Header.Set("Accept", "application/json")
		if c.DeviceID != "" {
			req.Header.Set("X-Device-ID", c.DeviceID)
		}
		if input != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if credential != "" {
			req.Header.Set("Authorization", "Bearer "+credential)
		}

		resp, err := httpClient.Do(req)
		if err != nil {
			// URL errors include the endpoint, device ID and cursor. Only
			// propagate the error class to the outbox and status page.
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return context.DeadlineExceeded
			}
			return errors.New("sync center unreachable")
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if output == nil {
				resp.Body.Close()
				return nil
			}
			err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(output)
			resp.Body.Close()
			if err != nil {
				if err == io.EOF {
					return fmt.Errorf("decode sync response: EOF (sync center returned an empty body; usually a conflict with an empty remote payload — update the sync center)")
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if errors.Is(err, io.ErrUnexpectedEOF) {
					return io.ErrUnexpectedEOF
				}
				return errors.New("invalid sync response")
			}
			return nil
		}

		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if !isRetryableStatus(resp.StatusCode) || attempt >= maxRetryAttempts {
			return fmt.Errorf("sync server returned %d", resp.StatusCode)
		}
		delay := c.jitterRetryDelay(c.retryDelay(resp.Header.Get("Retry-After"), attempt))
		if err := c.waitForRetry(ctx, delay); err != nil {
			return fmt.Errorf("sync retry: %w", err)
		}
	}
}

func (c *Client) jitterRetryDelay(delay time.Duration) time.Duration {
	if c.retryJitter != nil {
		return c.retryJitter(delay)
	}
	if delay <= 0 {
		return 0
	}
	return delay + time.Duration(rand.Int64N(int64(delay/4)+1))
}

func isRetryableStatus(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
}

func (c *Client) retryDelay(retryAfter string, attempt int) time.Duration {
	if retryAfter != "" {
		if seconds, err := strconv.ParseUint(strings.TrimSpace(retryAfter), 10, 31); err == nil {
			return time.Duration(seconds) * time.Second
		}
		if retryAt, err := http.ParseTime(retryAfter); err == nil {
			now := time.Now()
			if c.retryNow != nil {
				now = c.retryNow()
			}
			if delay := retryAt.Sub(now); delay > 0 {
				return delay
			}
			return 0
		}
	}
	delay := initialRetryDelay << attempt
	if delay > maxRetryDelay {
		return maxRetryDelay
	}
	return delay
}

func (c *Client) waitForRetry(ctx context.Context, delay time.Duration) error {
	if c.retryWait != nil {
		return c.retryWait(ctx, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
