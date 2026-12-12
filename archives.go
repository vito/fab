// Package fab keeps a durable index of the agent sessions a Dagger engine
// retains, and serves it over HTTP.
package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Manifest is the part of an engine's per-trace archive manifest that fab
// indexes.
type Manifest struct {
	TraceID   string     `json:"traceID"`
	Title     string     `json:"title"`
	State     string     `json:"state"`
	StartedAt time.Time  `json:"startedAt"`
	ClosedAt  *time.Time `json:"closedAt,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	SizeBytes int64      `json:"sizeBytes"`
}

// Client lists the archives of a Dagger engine session's telemetry API.
type Client struct {
	// BaseURL is the session's API root, e.g. http://127.0.0.1:1234.
	BaseURL string
	// Token authenticates as the basic-auth username, with no password.
	Token string
	// HTTP defaults to http.DefaultClient.
	HTTP *http.Client
	// Self is the trace ID of the caller's own session, if known. The
	// engine leaves it out of the listing even though it retains it.
	Self string
}

// ClientFromEnv builds a Client from DAGGER_SESSION_PORT and
// DAGGER_SESSION_TOKEN, which Dagger sets in withExec and
// `dagger api with-session`, and takes Self from TRACEPARENT.
func ClientFromEnv() (*Client, error) {
	port := os.Getenv("DAGGER_SESSION_PORT")
	token := os.Getenv("DAGGER_SESSION_TOKEN")
	var missing []string
	if port == "" {
		missing = append(missing, "DAGGER_SESSION_PORT")
	}
	if token == "" {
		missing = append(missing, "DAGGER_SESSION_TOKEN")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s not set: run fab inside a Dagger session, e.g. `dagger api with-session fab serve`", strings.Join(missing, " and "))
	}
	return &Client{
		BaseURL: "http://127.0.0.1:" + port,
		Token:   token,
		Self:    traceID(os.Getenv("TRACEPARENT")),
	}, nil
}

// traceID extracts the trace ID from a W3C traceparent,
// 00-<trace ID>-<span ID>-<flags>.
func traceID(traceparent string) string {
	parts := strings.Split(traceparent, "-")
	if len(parts) != 4 || len(parts[1]) != 32 {
		return ""
	}
	return parts[1]
}

// pageSize is the most the engine returns per page.
const pageSize = 100

// Archives lists every archive the engine retains, following pages until
// the engine reports no next one.
func (c *Client) Archives(ctx context.Context) ([]Manifest, error) {
	var all []Manifest
	after := ""
	for {
		q := url.Values{"limit": {fmt.Sprint(pageSize)}}
		if after != "" {
			q.Set("after", after)
		}
		var page struct {
			Archives []Manifest `json:"archives"`
			Next     string     `json:"next"`
		}
		if err := c.get(ctx, "/v1/telemetry/archives?"+q.Encode(), &page); err != nil {
			return nil, err
		}
		all = append(all, page.Archives...)
		if page.Next == "" {
			return all, nil
		}
		if page.Next == after {
			return nil, fmt.Errorf("list archives: engine repeated page after %s", after)
		}
		after = page.Next
	}
}

func (c *Client) get(ctx context.Context, path string, dest any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.Token, "")
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("GET %s: %s: %s", path, resp.Status, body)
	}
	if err := json.NewDecoder(resp.Body).Decode(dest); err != nil {
		return fmt.Errorf("GET %s: decode: %w", path, err)
	}
	return nil
}
