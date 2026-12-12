package fab

import (
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func TestUIPages(t *testing.T) {
	srv, _ := apiServer(t)
	for _, p := range []string{"/", "/ws/anything", "/ws/fab/notes/dogfood", "/scopes", "/sessions", "/memory", "/static/app.js", "/static/app.css", "/static/theme.js"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("GET %s: %s", p, resp.Status)
		}
	}
}

// The logo and favicon are a 16×16 grid of pixels in theme.js, each a
// colour theme.js knows (b body, d door, s smoke) or see-through.
func TestLogoPixels(t *testing.T) {
	src, err := webFS.ReadFile("web/theme.js")
	if err != nil {
		t.Fatal(err)
	}
	_, art, ok := strings.Cut(string(src), "const FACTORY = [")
	art, _, ok2 := strings.Cut(art, "];")
	if !ok || !ok2 {
		t.Fatal("no FACTORY pixel grid in theme.js")
	}
	rows := regexp.MustCompile(`"([^"]*)"`).FindAllStringSubmatch(art, -1)
	if len(rows) != 16 {
		t.Fatalf("FACTORY has %d rows, want 16", len(rows))
	}
	for i, r := range rows {
		if !regexp.MustCompile(`^[.bds]{16}$`).MatchString(r[1]) {
			t.Errorf("FACTORY row %d %q: want 16 of . b d s", i, r[1])
		}
	}
}

// Every page sets its theme (and favicon) in its <head>, after the
// stylesheet whose variables theme.js reads, so it paints in it.
func TestUIPagesLoadTheme(t *testing.T) {
	srv, _ := apiServer(t)
	for _, p := range []string{"/", "/ws/anything", "/scopes", "/sessions", "/memory"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		head, _, _ := strings.Cut(string(b), "</head>")
		css := strings.Index(head, `<link rel="stylesheet" href="/static/app.css">`)
		theme := strings.Index(head, `<script src="/static/theme.js"></script>`)
		if css < 0 || theme < css {
			t.Errorf("GET %s: <head> should load app.css, then theme.js", p)
		}
	}
}
