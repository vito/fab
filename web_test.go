package fab

import (
	"net/http"
	"testing"
)

func TestUIPages(t *testing.T) {
	srv, _ := apiServer(t)
	for _, p := range []string{"/", "/ws/anything", "/sessions", "/memory", "/static/app.js", "/static/app.css"} {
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
