package fab

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestUIPages(t *testing.T) {
	srv, _ := apiServer(t)
	for _, p := range []string{"/", "/ws/anything", "/sessions", "/memory", "/static/app.js", "/static/app.css", "/static/theme.js"} {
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

// Every page sets its theme (and favicon) in its <head>, after the
// stylesheet whose variables theme.js reads, so it paints in it.
func TestUIPagesLoadTheme(t *testing.T) {
	srv, _ := apiServer(t)
	for _, p := range []string{"/", "/ws/anything", "/sessions", "/memory"} {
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
