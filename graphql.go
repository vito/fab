package fab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// GraphQLError is one entry of a GraphQL response's errors.
type GraphQLError struct {
	Message string `json:"message"`
	Path    []any  `json:"path,omitempty"`
}

// GraphQLErrors is a failed query: the errors the engine returned.
type GraphQLErrors []GraphQLError

// GraphQL request errors precede execution and have no response path.
// A field error in the same response rules out a safe retry.
func (es GraphQLErrors) requestRejected() bool {
	for _, e := range es {
		if len(e.Path) != 0 {
			return false
		}
	}
	return len(es) > 0
}

func (es GraphQLErrors) Error() string {
	msgs := make([]string, len(es))
	for i, e := range es {
		msgs[i] = e.Message
	}
	return strings.Join(msgs, "; ")
}

// Query posts a GraphQL query to the session's /query endpoint and decodes
// the response's data into dest (if non-nil). It is the whole of fab's engine
// client: no SDK, just a query string and variables.
func (c *Client) Query(ctx context.Context, query string, vars map[string]any, dest any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/query", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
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
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	var res struct {
		Data   json.RawMessage `json:"data"`
		Errors GraphQLErrors   `json:"errors"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("POST /query: %s: %s", resp.Status, truncate(string(raw), 512))
		}
		return fmt.Errorf("POST /query: decode: %w", err)
	}
	if len(res.Errors) > 0 {
		return res.Errors
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("POST /query: %s", resp.Status)
	}
	if dest == nil || len(res.Data) == 0 {
		return nil
	}
	return json.Unmarshal(res.Data, dest)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
