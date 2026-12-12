package fab

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// DefaultCloudURL is Dagger Cloud's web address.
const DefaultCloudURL = "https://dagger.cloud"

// CloudLinks builds Dagger Cloud links as the dagger CLI does:
// <URL>/<Org>/traces/<trace ID>, with ?span=<span ID> to select a span.
type CloudLinks struct {
	Org string `json:"org"`
	URL string `json:"url"` // the web app's base, default DefaultCloudURL
}

// Trace is the link to trace (and span, if set), or "" without an org or
// a trace.
func (c CloudLinks) Trace(trace, span string) string {
	if c.Org == "" || trace == "" {
		return ""
	}
	base := strings.TrimRight(c.URL, "/")
	if base == "" {
		base = DefaultCloudURL
	}
	u := base + "/" + url.PathEscape(c.Org) + "/traces/" + url.PathEscape(trace)
	if span != "" {
		u += "?span=" + url.QueryEscape(span)
	}
	return u
}

// SessionTraceURL asks the engine for the Dagger Cloud URL of c's session's
// trace: `cloud { traceUrl }`, which names the session's main client's Cloud
// org and the trace of the request, the session's own when the request
// carries no trace context of its own (as fab's don't). It fails when the
// session has no Cloud org (`dagger login`).
func SessionTraceURL(ctx context.Context, c *Client) (string, error) {
	var d struct {
		Cloud struct {
			TraceURL string `json:"traceUrl"`
		}
	}
	err := c.Query(ctx, `{ cloud { traceUrl } }`, nil, &d)
	if err != nil && strings.Contains(err.Error(), "traceUrl") {
		// An engine from before the identifier casing change.
		var old struct {
			Cloud struct {
				TraceURL string `json:"traceURL"`
			}
		}
		if err2 := c.Query(ctx, `{ cloud { traceURL } }`, nil, &old); err2 == nil {
			return old.Cloud.TraceURL, nil
		}
	}
	if err != nil {
		return "", err
	}
	if d.Cloud.TraceURL == "" {
		return "", errors.New("the engine gave no trace URL")
	}
	return d.Cloud.TraceURL, nil
}

var cloudTracePath = regexp.MustCompile(`^(.*)/([^/]+)/traces/([0-9a-f]{32})$`)

// parseTraceURL splits a Cloud trace URL, <base>/<org>/traces/<trace ID>,
// as the engine's cloud.traceUrl and the CLI build it.
func parseTraceURL(s string) (base, org, trace string, ok bool) {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", "", "", false
	}
	m := cloudTracePath.FindStringSubmatch(u.Path)
	if m == nil {
		return "", "", "", false
	}
	u.Path, u.RawQuery, u.Fragment = m[1], "", ""
	return strings.TrimRight(u.String(), "/"), m[2], m[3], true
}
