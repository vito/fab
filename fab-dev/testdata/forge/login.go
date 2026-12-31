package main

// Put in cmd/fab by the tangled-setup probe: every account server, and the
// public record of accounts, is testdata/forge's.

import (
	"context"
	"net/http"

	"github.com/vito/fab"
)

var fixtureLogin = fab.AtprotoLogin{HTTP: fixtureServer{}, LookupTXT: func(context.Context, string) ([]string, error) {
	return []string{"did=did:plc:meeeeeeeeeeeeeeeeeeeeeee"}, nil
}}

type fixtureServer struct{}

func (fixtureServer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host, req.Host = "http", "provider:8003", ""
	return http.DefaultTransport.RoundTrip(req)
}
