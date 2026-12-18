package mihomo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HTTPStatusError reports a non-success controller response without secrets.
type HTTPStatusError struct {
	StatusCode int
	Path       string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("controller request %s returned HTTP %d", e.Path, e.StatusCode)
}

// Controller is a client for one mihomo external controller endpoint.
type Controller struct {
	BaseURL string
	Secret  string
	client  *http.Client
}

// NewController constructs a controller client that ignores environment proxies.
func NewController(baseURL, secret string) *Controller {
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		DisableKeepAlives:     true,
		TLSHandshakeTimeout:   2 * time.Second,
		ResponseHeaderTimeout: 0,
	}
	return &Controller{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Secret:  secret,
		client:  &http.Client{Transport: transport},
	}
}

func (c *Controller) do(ctx context.Context, path string) (*http.Response, error) {
	if c == nil || c.BaseURL == "" {
		return nil, fmt.Errorf("controller endpoint is not configured")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("build controller request %s: %w", path, err)
	}
	if c.Secret != "" {
		request.Header.Set("Authorization", "Bearer "+c.Secret)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("controller request %s failed: %w", path, err)
	}
	return response, nil
}

// Ready checks that the controller answers a harmless read request.
func (c *Controller) Ready(ctx context.Context) error {
	err := c.probe(ctx, "/version")
	if err == nil {
		return nil
	}
	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) && (statusErr.StatusCode == http.StatusNotFound || statusErr.StatusCode == http.StatusMethodNotAllowed) {
		if fallbackErr := c.probe(ctx, "/configs"); fallbackErr == nil {
			return nil
		}
	}
	return err
}

func (c *Controller) probe(ctx context.Context, path string) error {
	response, err := c.do(ctx, path)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return &HTTPStatusError{StatusCode: response.StatusCode, Path: path}
	}
	return nil
}

// ProviderLoaded reports whether the named provider has loaded proxies.
func (c *Controller) ProviderLoaded(ctx context.Context, name string) (bool, int, error) {
	response, err := c.do(ctx, "/providers/proxies")
	if err != nil {
		return false, 0, err
	}
	body, readErr := readBody(response)
	if readErr != nil {
		return false, 0, readErr
	}
	if response.StatusCode == http.StatusNotFound {
		return c.providerByName(ctx, name)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return false, 0, &HTTPStatusError{StatusCode: response.StatusCode, Path: "/providers/proxies"}
	}
	return parseProvidersBody(body, name)
}

func (c *Controller) providerByName(ctx context.Context, name string) (bool, int, error) {
	path := "/providers/proxies/" + url.PathEscape(name)
	response, err := c.do(ctx, path)
	if err != nil {
		return false, 0, err
	}
	body, readErr := readBody(response)
	if readErr != nil {
		return false, 0, readErr
	}
	if response.StatusCode == http.StatusNotFound {
		return false, 0, nil
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return false, 0, &HTTPStatusError{StatusCode: response.StatusCode, Path: path}
	}
	if found, count, err := parseProvidersBody(body, name); err != nil || found {
		return found, count, err
	}
	count, err := parseProviderObject(body)
	if err != nil {
		return false, 0, err
	}
	return true, count, nil
}

func readBody(response *http.Response) ([]byte, error) {
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("read controller response: %w", err)
	}
	return body, nil
}

func parseProvidersBody(body []byte, name string) (bool, int, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return false, 0, fmt.Errorf("parse controller providers response: %w", err)
	}
	if rawProviders, ok := top["providers"]; ok {
		var providers map[string]json.RawMessage
		if err := json.Unmarshal(rawProviders, &providers); err != nil {
			return false, 0, fmt.Errorf("parse controller providers map: %w", err)
		}
		rawProvider, ok := providers[name]
		if !ok {
			return false, 0, nil
		}
		count, err := parseProviderObject(rawProvider)
		return true, count, err
	}
	if rawProvider, ok := top[name]; ok {
		count, err := parseProviderObject(rawProvider)
		return true, count, err
	}
	if _, ok := top["proxies"]; ok {
		count, err := parseProviderObject(body)
		return true, count, err
	}
	return false, 0, nil
}

func parseProviderObject(body []byte) (int, error) {
	var object struct {
		Proxies []json.RawMessage `json:"proxies"`
	}
	if err := json.Unmarshal(body, &object); err != nil {
		return 0, fmt.Errorf("parse controller provider response: %w", err)
	}
	return len(object.Proxies), nil
}

// DashboardAvailable reports whether the configured external UI answers.
func (c *Controller) DashboardAvailable(ctx context.Context) (bool, error) {
	response, err := c.do(ctx, "/ui/")
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode >= 200 && response.StatusCode < 400 {
		return true, nil
	}
	return false, nil
}
