package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"duit.company/relay/internal/sentinel"
)

var (
	ErrInsufficientPermissions  = errors.New("insufficient permissions for workspace scope (403 insufficientPermissions)")
	ErrGoogleUnauthorized       = errors.New("google authentication expired or revoked (401 unauthorized)")
	ErrGoogleAPIDisabled        = errors.New("google api is not enabled for this project or account")
	ErrGoogleRateLimited        = errors.New("google api rate limit or quota exceeded")
	ErrGoogleServiceUnavailable = errors.New("google api temporarily unavailable")
)

const (
	DefaultHTTPTimeout           = 15 * time.Second
	MaxGoogleResponseBytes int64 = 10 << 20 // 10 MiB
)

var defaultGoogleTransport = &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          64,
	MaxIdleConnsPerHost:   16,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
}

var defaultGoogleHTTPClient = &http.Client{
	Timeout:   DefaultHTTPTimeout,
	Transport: defaultGoogleTransport,
}

// DefaultGoogleHTTPClient returns the shared pooled HTTP client for Google Workspace requests.
func DefaultGoogleHTTPClient() *http.Client {
	return defaultGoogleHTTPClient
}

// readBoundedBody reads at most maxBytes from r, returning an error if the response exceeds the limit.
func readBoundedBody(r io.Reader, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = MaxGoogleResponseBytes
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response body exceeded %d byte limit", maxBytes)
	}
	return data, nil
}

// GoogleAPIError captures structured error details from Google REST & OAuth responses
// while preserving HTTP status and body context for downstream matching and logging.
type GoogleAPIError struct {
	StatusCode int
	Status     string
	Reason     string
	Message    string
	RetryAfter time.Duration
	Sentinel   error
	RawBody    string
}

func (e *GoogleAPIError) Error() string {
	detail := strings.TrimSpace(e.RawBody)
	if detail == "" {
		detail = strings.TrimSpace(e.Message)
	}
	if detail == "" && e.Sentinel != nil {
		detail = e.Sentinel.Error()
	}
	if len(detail) > 2048 {
		detail = detail[:2048] + "...(truncated)"
	}
	if e.RetryAfter > 0 {
		return fmt.Sprintf("google api error (HTTP %d, retry after %s): %s", e.StatusCode, e.RetryAfter, detail)
	}
	return fmt.Sprintf("google api error (HTTP %d): %s", e.StatusCode, detail)
}

func (e *GoogleAPIError) Unwrap() error {
	return e.Sentinel
}

func parseRetryAfter(val string) time.Duration {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return 0
	}
	if secs, err := strconv.Atoi(trimmed); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(trimmed); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

type googleErrorEnvelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
	Errors  []struct {
		Reason  string `json:"reason"`
		Message string `json:"message"`
	} `json:"errors"`
	Details []struct {
		Reason string `json:"reason"`
	} `json:"details"`
}

// CheckGoogleAPIResponse verifies the HTTP status code and body of a Google API response.
func CheckGoogleAPIResponse(resp *http.Response, body []byte) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}

	bodyStr := string(body)
	apiErr := &GoogleAPIError{
		StatusCode: resp.StatusCode,
		RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		RawBody:    bodyStr,
	}

	var rawMap struct {
		Error            json.RawMessage `json:"error"`
		ErrorDescription string          `json:"error_description"`
	}
	var reasons []string
	if err := json.Unmarshal(body, &rawMap); err == nil && len(rawMap.Error) > 0 {
		var oauthErr string
		if json.Unmarshal(rawMap.Error, &oauthErr) == nil {
			apiErr.Reason = oauthErr
			apiErr.Message = rawMap.ErrorDescription
			reasons = append(reasons, oauthErr)
		} else {
			var gErr googleErrorEnvelope
			if json.Unmarshal(rawMap.Error, &gErr) == nil {
				apiErr.Status = gErr.Status
				apiErr.Message = gErr.Message
				for _, e := range gErr.Errors {
					if e.Reason != "" {
						reasons = append(reasons, e.Reason)
					}
				}
				for _, d := range gErr.Details {
					if d.Reason != "" {
						reasons = append(reasons, d.Reason)
					}
				}
				if len(reasons) > 0 {
					apiErr.Reason = reasons[0]
				} else if gErr.Status != "" {
					apiErr.Reason = gErr.Status
				}
			}
		}
	}

	combined := strings.Join(append(reasons, apiErr.Status, apiErr.Message, bodyStr), " ")
	switch {
	case strings.Contains(combined, "invalid_grant"):
		apiErr.Sentinel = sentinel.ErrInvalidGrant
	case resp.StatusCode == http.StatusUnauthorized:
		apiErr.Sentinel = ErrGoogleUnauthorized
	case resp.StatusCode == http.StatusForbidden:
		switch {
		case strings.Contains(combined, "insufficientPermissions") ||
			strings.Contains(combined, "insufficient_scope") ||
			strings.Contains(combined, "Insufficient Permission"):
			apiErr.Sentinel = ErrInsufficientPermissions
		case strings.Contains(combined, "rateLimitExceeded") ||
			strings.Contains(combined, "userRateLimitExceeded") ||
			strings.Contains(combined, "quotaExceeded") ||
			strings.Contains(combined, "RESOURCE_EXHAUSTED"):
			apiErr.Sentinel = ErrGoogleRateLimited
		case strings.Contains(combined, "accessNotConfigured") ||
			strings.Contains(combined, "SERVICE_DISABLED") ||
			strings.Contains(combined, "has not been used in project"):
			apiErr.Sentinel = ErrGoogleAPIDisabled
		}
	case resp.StatusCode == http.StatusTooManyRequests:
		apiErr.Sentinel = ErrGoogleRateLimited
	case resp.StatusCode == http.StatusBadGateway ||
		resp.StatusCode == http.StatusServiceUnavailable ||
		resp.StatusCode == http.StatusGatewayTimeout:
		apiErr.Sentinel = ErrGoogleServiceUnavailable
	}

	return apiErr
}

// DoGoogleRequest performs an HTTP request with Bearer authorization and error inspection.
func DoGoogleRequest(ctx context.Context, client *http.Client, method, url, token string, body []byte) ([]byte, error) {
	if client == nil {
		client = defaultGoogleHTTPClient
	}

	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("google api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := readBoundedBody(resp.Body, MaxGoogleResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if err := CheckGoogleAPIResponse(resp, respBytes); err != nil {
		return respBytes, err
	}

	return respBytes, nil
}
