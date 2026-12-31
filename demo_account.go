package fab

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
)

// DemoAccount is the demo's account on Tangled, connected as alice.example
// until something else is done with it. The people and servers it logs in to
// are made up here, so nothing leaves this process: bob.example can connect
// too, offline.example's server is down, and nobody else has an account. A
// server takes any password but "wrong".
func DemoAccount(dir string) (*TangledAccount, error) {
	a := &TangledAccount{Dir: dir, Login: AtprotoLogin{HTTP: demoAtproto{}, LookupTXT: demoAtproto{}.lookup}}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		return a, err
	}
	return a, a.save("alice.example", "demo")
}

var demoPeople = map[string]string{ // handle -> DID
	"alice.example":   "did:plc:aliceaaaaaaaaaaaaaaaaaaa",
	"bob.example":     "did:plc:bobbbbbbbbbbbbbbbbbbbbbb",
	"offline.example": "did:plc:offlineeeeeeeeeeeeeeeeee",
}

type demoAtproto struct{}

func (demoAtproto) lookup(_ context.Context, name string) ([]string, error) {
	// Bob's is on his site instead.
	if did := demoPeople[strings.TrimPrefix(name, "_atproto.")]; did != "" && name != "_atproto.bob.example" {
		return []string{"did=" + did}, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

func (demoAtproto) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusNotFound, any(nil)
	answer := func(v any) { status, body = http.StatusOK, v }
	switch host, path := req.URL.Host, req.URL.Path; {
	case host == "bob.example" && path == "/.well-known/atproto-did":
		answer(json.RawMessage(demoPeople[host]))
	case host == "plc.directory":
		for handle, did := range demoPeople {
			if path == "/"+did {
				answer(map[string]any{"id": did, "alsoKnownAs": []string{"at://" + handle},
					"service": []any{map[string]string{"id": "#atproto_pds", "serviceEndpoint": "https://pds." + handle}}})
			}
		}
	case host == "pds.offline.example":
		return nil, errors.New("connection refused")
	case strings.HasSuffix(path, ".createSession"):
		var in struct{ Identifier, Password string }
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			return nil, err
		}
		if in.Password == "wrong" {
			status = http.StatusUnauthorized
			break
		}
		answer(map[string]string{"did": in.Identifier, "accessJwt": "demo", "refreshJwt": "demo"})
	case strings.HasSuffix(path, ".deleteSession"):
		status = http.StatusOK
	}
	raw, ok := body.(json.RawMessage)
	if !ok {
		raw, _ = json.Marshal(body)
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(raw))), Request: req}, nil
}
