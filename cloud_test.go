package fab

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCloudLinks(t *testing.T) {
	c := CloudLinks{Org: "acme", URL: "https://dagger.cloud/"}
	if got, want := c.Trace("0123456789abcdef0123456789abcdef", ""), "https://dagger.cloud/acme/traces/0123456789abcdef0123456789abcdef"; got != want {
		t.Errorf("trace link %q; want %q", got, want)
	}
	if got, want := c.Trace("0123456789abcdef0123456789abcdef", "00f067aa0ba902b7"), "https://dagger.cloud/acme/traces/0123456789abcdef0123456789abcdef?span=00f067aa0ba902b7"; got != want {
		t.Errorf("span link %q; want %q", got, want)
	}
	if got := (CloudLinks{}).Trace("0123456789abcdef0123456789abcdef", ""); got != "" {
		t.Errorf("a link without an org: %q", got)
	}
	const id = "0123456789abcdef0123456789abcdef"
	at := CloudLinks{Org: "an org", URL: "https://cloud.example/base/"}
	for _, x := range []struct {
		links               CloudLinks
		trace, handle, want string
	}{
		{c, id, "MIGURQQC", "https://dagger.cloud/acme/traces/" + id + "?agent=MIGURQQC"},
		{at, id, "a/b&c=(d)#e", "https://cloud.example/base/an%20org/traces/" + id + "?agent=a%2Fb%26c%3D%28d%29%23e"},
		{at, id, "", "https://cloud.example/base/an%20org/traces/" + id},
		{at, "", "MIGURQQC", ""},
		{CloudLinks{URL: "https://dagger.cloud"}, id, "MIGURQQC", ""},
	} {
		if got := x.links.Agent(x.trace, x.handle); got != x.want {
			t.Errorf("agent link %q; want %q", got, x.want)
		}
	}
	base, org, trace, ok := parseTraceURL("https://dagger.cloud/dagger/traces/62f2119abf8095929bb2a8e8fe903aef")
	if !ok || base != "https://dagger.cloud" || org != "dagger" || trace != "62f2119abf8095929bb2a8e8fe903aef" {
		t.Errorf("parsed %q %q %q %v", base, org, trace, ok)
	}
	if _, _, _, ok := parseTraceURL("https://dagger.cloud/"); ok {
		t.Error("parsed a URL with no trace")
	}
}

// fab.toml's [cloud] wins, then the environment and config the dagger CLI
// reads, then what the engine said; the URL defaults to dagger.cloud.
func TestCloudConfig(t *testing.T) {
	dir := t.TempDir()
	env := map[string]string{}
	c := &CloudConfig{Path: filepath.Join(dir, "fab.toml"), ConfigHome: filepath.Join(dir, "config"), Getenv: func(k string) string { return env[k] }}
	if got := c.Links(); got.Org != "" || got.URL != DefaultCloudURL {
		t.Errorf("nothing configured: %+v", got)
	}
	c.Learn("https://dagger.cloud/learned/traces/62f2119abf8095929bb2a8e8fe903aef")
	if got := c.Links(); got.Org != "learned" {
		t.Errorf("learned from the engine: %+v", got)
	}
	os.MkdirAll(filepath.Join(dir, "config", "dagger"), 0o755)
	os.WriteFile(filepath.Join(dir, "config", "dagger", "org"), []byte(`{"id":"1","name":"login"}`), 0o600)
	if got := c.Links(); got.Org != "login" {
		t.Errorf("dagger login's org: %+v", got)
	}
	env["DAGGER_CLOUD_TOKEN"] = "dag_tokenorg_s3cret"
	env["DAGGER_CLOUD_URL"] = "https://feature-api.preview.dagger.cloud"
	if got := c.Links(); got.Org != "tokenorg" || got.URL != "https://feature-v3.preview.dagger.cloud" {
		t.Errorf("from the environment: %+v", got)
	}
	os.WriteFile(c.Path, []byte("[cloud]\norg = \"mine\"\nurl = \"https://cloud.example/\"\n"), 0o644)
	if got := c.Links(); got.Org != "mine" || got.URL != "https://cloud.example" {
		t.Errorf("fab.toml: %+v", got)
	}
	// Read again when it changes.
	time.Sleep(10 * time.Millisecond)
	os.WriteFile(c.Path, []byte("[cloud]\norg = \"other\"\n"), 0o644)
	if got := c.Links(); got.Org != "other" || got.URL != "https://feature-v3.preview.dagger.cloud" {
		t.Errorf("fab.toml changed: %+v", got)
	}
}
