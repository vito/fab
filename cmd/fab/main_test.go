package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vito/fab"
	"modernc.org/sqlite"
)

// As in the root package's TestMain: a slow disk must not fail these.
func TestMain(m *testing.M) {
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, _ string) error {
		_, err := conn.ExecContext(context.Background(), "PRAGMA synchronous=OFF", nil)
		return err
	})
	os.Exit(m.Run())
}

// Start shutdown inside Step: the runner must stop taking work but keep
// serving even a single-attempt registration until this step commits.
type registeringFactory struct {
	fab.DemoFactory
	stop context.CancelFunc
	url  string
}

func (f registeringFactory) Step(ctx context.Context, ws string, state fab.State, event json.RawMessage) (json.RawMessage, error) {
	f.stop()
	client := http.Client{Timeout: 2 * time.Second}
	for _, req := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/tick", `{}`, 503},
		{"GET", "/preflight", "", 503},
		{"POST", "/reviews", `{"nonce":"01234567890123456789","round":1,"head":"abc","labels":["one"]}`, 200},
		{"GET", "/reviews", "", 200},
	} {
		request, err := http.NewRequestWithContext(ctx, req.method, f.url+"/v1/workstreams/"+ws+req.path, strings.NewReader(req.body))
		if err != nil {
			return nil, err
		}
		request.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(request)
		if err != nil {
			return nil, err
		}
		resp.Body.Close()
		if resp.StatusCode != req.want {
			return nil, fmt.Errorf("%s: %s", req.path, resp.Status)
		}
	}
	return f.DemoFactory.Step(ctx, ws, state, event)
}

func TestShutdownDuringRegistration(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	store, err := fab.OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	r := &fab.Runner{Store: store, Agents: &fab.DemoAgents{}, Factory: registeringFactory{stop: stop, url: "http://" + ln.Addr().String()}}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: fab.Handler(store, r)}
	w, err := r.Create(ctx, fab.Workstream{Title: "registration"})
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := serveHTTP(ctx, srv, ln, r, 5*time.Second)
	if err != nil || len(cancelled) != 0 {
		t.Fatalf("cancelled %v: %v", cancelled, err)
	}
	got, _, err := store.Workstream(t.Context(), w.ID)
	if err != nil || got.Phase != "build" {
		t.Fatalf("did not commit step after shutdown: %+v, %v", got, err)
	}
}
