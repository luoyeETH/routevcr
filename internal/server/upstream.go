package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/luoyeETH/routevcr/internal/config"
	"github.com/luoyeETH/routevcr/internal/protocol"
)

type upstreamClient struct {
	client *http.Client
}

func newUpstreamClient() *upstreamClient {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &upstreamClient{
		// Global Client.Timeout stays unset so long-lived SSE streams are governed by
		// request contexts and per-provider StreamWatchdog TTFT/idle timeouts.
		client: &http.Client{Transport: transport},
	}
}

func (u *upstreamClient) do(
	ctx context.Context,
	provider config.ProviderConfig,
	targetFormat protocol.Format,
	body []byte,
	stream bool,
	requestID string,
) (*http.Response, error) {
	path := "/v1/chat/completions"
	if targetFormat == protocol.FormatAnthropic {
		path = "/v1/messages"
	}
	url := strings.TrimRight(provider.BaseURL, "/") + path

	reqCtx := ctx
	var cancel context.CancelFunc
	if !stream && provider.Timeout.Std() > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, provider.Timeout.Std())
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return nil, fmt.Errorf("build upstream request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	if requestID != "" {
		req.Header.Set("X-Request-Id", requestID)
	}

	switch targetFormat {
	case protocol.FormatAnthropic:
		if provider.APIKey != "" {
			req.Header.Set("x-api-key", provider.APIKey)
		}
		version := provider.AnthropicVersion
		if version == "" {
			version = "2023-06-01"
		}
		req.Header.Set("anthropic-version", version)
	default:
		if provider.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+provider.APIKey)
		}
	}

	for k, v := range provider.Headers {
		req.Header.Set(k, v)
	}

	resp, err := u.client.Do(req)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return nil, err
	}
	if cancel != nil {
		resp.Body = &cancelOnCloseBody{rc: resp.Body, cancel: cancel}
	}
	return resp, nil
}

type cancelOnCloseBody struct {
	rc     io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnCloseBody) Read(p []byte) (int, error) {
	return c.rc.Read(p)
}

func (c *cancelOnCloseBody) Close() error {
	err := c.rc.Close()
	c.cancel()
	return err
}
