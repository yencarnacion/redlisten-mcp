package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type apiClient struct {
	base, key string
	http      *http.Client
}

func newAPI(base, key string) *apiClient {
	return &apiClient{base: base, key: key, http: &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type apiError struct {
	status              int
	message, retryAfter string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("Redlisten HTTP %d: %s", e.status, e.message)
	if e.retryAfter != "" {
		msg += " (Retry-After: " + e.retryAfter + ")"
	}
	return msg
}

func (a *apiClient) get(ctx context.Context, path string, query url.Values, accept string) ([]byte, error) {
	endpoint := a.base + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	req.Header.Set("Accept", accept)
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("contacting Redlisten: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var payload struct{ Error struct{ Message string } }
		json.NewDecoder(io.LimitReader(resp.Body, 8<<10)).Decode(&payload)
		msg := strings.ReplaceAll(payload.Error.Message, a.key, "[redacted]")
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return nil, &apiError{resp.StatusCode, msg, resp.Header.Get("Retry-After")}
	}
	const maxSize = 8 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxSize {
		return nil, errors.New("Redlisten response exceeds 8 MiB; request a smaller page")
	}
	return body, nil
}
