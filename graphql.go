package fab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

func (es GraphQLErrors) Error() string {
	msgs := make([]string, len(es))
	for i, e := range es {
		msgs[i] = e.Message
	}
	return strings.Join(msgs, "; ")
}

// closedSession starts the message `dagger session` answers every query
// with once the engine has retired its session (sessionLostError in
// dagger/dagger's engine/client). The process lives on, and nothing but the
// text tells this from an error of the query's: it is matched only here and
// where the ledger recorded it (requeueSettlements).
const closedSession = `engine closed session "`

// sessionClosed reports whether err is a session saying that it is over for
// good. Such a query never reached the engine. A timeout, a lost connection
// or an error raised while running the query (it has a path) says no such
// thing.
func sessionClosed(err error) bool {
	var es GraphQLErrors
	return errors.As(err, &es) && len(es) == 1 && len(es[0].Path) == 0 && strings.HasPrefix(es[0].Message, closedSession)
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
