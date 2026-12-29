package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
)

// DefaultCloudURL is Dagger Cloud's web address.
const DefaultCloudURL = "https://dagger.cloud"

// CloudLinks builds Dagger Cloud links as the dagger CLI does:
// <URL>/<Org>/traces/<trace ID>, with ?span=<span ID> to select a span or
// ?agent=<handle> an agent's transcript.
type CloudLinks struct {
	Org string `json:"org" toml:"org"`
	URL string `json:"url" toml:"url"` // the web app's base, default DefaultCloudURL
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

// Agent is the link to an agent's transcript in trace, the trace it was
// spawned in: Cloud selects the agent whose handle ?agent= names. A span
// won't do: an agent's loop span can lead to its parent's spawn call.
// Without a handle it is the trace's link, without a trace "".
func (c CloudLinks) Agent(trace, handle string) string {
	u := c.Trace(trace, "")
	if u != "" && handle != "" {
		u += "?agent=" + url.QueryEscape(handle)
	}
	return u
}

// CloudConfig says where fab links to Dagger Cloud. Each setting comes from
// the first of: fab.toml's [cloud] (org, url); the environment and config
// the dagger CLI reads (DAGGER_CLOUD_TOKEN, "dag_<org>_...", or `dagger
// login`'s $XDG_CONFIG_HOME/dagger/org for the org; DAGGER_CLOUD_EXTERNAL_URL
// or DAGGER_CLOUD_URL's web app for the URL); what the engine said in a
// session's cloud.traceUrl (Learn). The URL defaults to DefaultCloudURL;
// without an org there are no links.
type CloudConfig struct {
	Path       string              // fab.toml
	Getenv     func(string) string // default os.Getenv
	ConfigHome string              // default $XDG_CONFIG_HOME, else ~/.config

	mu      sync.Mutex
	stamp   string
	toml    CloudLinks
	learned CloudLinks
}

// Links are the settings in force, or a zero Org if there is none.
func (c *CloudConfig) Links() CloudLinks {
	if c == nil {
		return CloudLinks{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readTOML()
	env := c.Getenv
	if env == nil {
		env = os.Getenv
	}
	out := c.toml
	if out.Org == "" {
		out.Org = orgOfToken(env("DAGGER_CLOUD_TOKEN"))
	}
	if out.Org == "" {
		out.Org = c.loginOrg(env)
	}
	if out.Org == "" {
		out.Org = c.learned.Org
	}
	if out.URL == "" {
		out.URL = cloudWebURL(env)
	}
	if out.URL == "" {
		out.URL = c.learned.URL
	}
	if out.URL == "" {
		out.URL = DefaultCloudURL
	}
	out.URL = strings.TrimRight(out.URL, "/")
	return out
}

// Learn notes the org and web app of a Cloud URL the engine gave (a
// session's cloud.traceUrl), for when nothing else names them.
func (c *CloudConfig) Learn(traceURL string) {
	base, org, _, ok := parseTraceURL(traceURL)
	if c == nil || !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.learned = CloudLinks{Org: org, URL: base}
}

// readTOML reads fab.toml's [cloud] again if the file changed (under c.mu).
func (c *CloudConfig) readTOML() {
	if c.Path == "" {
		return
	}
	fi, err := os.Stat(c.Path)
	if err != nil {
		c.stamp, c.toml = "", CloudLinks{}
		return
	}
	stamp := fmt.Sprintf("%d %s", fi.Size(), fi.ModTime().Format(time.RFC3339Nano))
	if stamp == c.stamp {
		return
	}
	c.stamp, c.toml = stamp, CloudLinks{}
	data, err := os.ReadFile(c.Path)
	if err != nil {
		return
	}
	var cfg struct {
		Cloud CloudLinks `toml:"cloud"`
	}
	if _, err := toml.Decode(string(data), &cfg); err != nil {
		log.Printf("cloud: %s: %v (fab.toml's [cloud] is ignored until it is fixed)", c.Path, err)
		return
	}
	c.toml = cfg.Cloud
}

// loginOrg is the org `dagger login` chose: $XDG_CONFIG_HOME/dagger/org,
// {"id", "name"}.
func (c *CloudConfig) loginOrg(env func(string) string) string {
	home := c.ConfigHome
	if home == "" {
		home = env("XDG_CONFIG_HOME")
	}
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = filepath.Join(h, ".config")
		}
	}
	if home == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(home, "dagger", "org"))
	if err != nil {
		return ""
	}
	var org struct{ Name string }
	json.Unmarshal(raw, &org)
	return org.Name
}

// orgOfToken is the org of a Dagger Cloud token, "dag_<org>_<secret>".
func orgOfToken(tok string) string {
	rest, ok := strings.CutPrefix(tok, "dag_")
	if !ok {
		return ""
	}
	org, _, ok := strings.Cut(rest, "_")
	if !ok {
		return ""
	}
	return org
}

// cloudWebURL is the web app the CLI links to, if the environment names
// one: DAGGER_CLOUD_EXTERNAL_URL, or the web app of DAGGER_CLOUD_URL's API
// (a preview's, or a local one).
func cloudWebURL(env func(string) string) string {
	if u := env("DAGGER_CLOUD_EXTERNAL_URL"); u != "" {
		return u
	}
	api, err := url.Parse(env("DAGGER_CLOUD_URL"))
	if err != nil || api.Host == "" {
		return ""
	}
	if prefix, ok := strings.CutSuffix(api.Hostname(), "-api.preview.dagger.cloud"); ok {
		return "https://" + prefix + "-v3.preview.dagger.cloud"
	}
	if h := api.Hostname(); h == "localhost" || h == "127.0.0.1" {
		return "http://localhost:3000"
	}
	return ""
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
