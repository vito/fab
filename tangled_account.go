package fab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// TangledAccount is the owner's account on Tangled, which he enters in
// Settings. fab keeps its app password in a file, never in fab.db, which
// people copy. The engine reads the file itself: only its path leaves here.
//
// Dir has "handle", which says whose account is connected, and that
// account's password in "<handle>.password". A builder at work holds that
// path, so a new password for the same account reaches it. And another
// account's can't be mistaken for it, whenever fab stops.
type TangledAccount struct {
	Dir   string
	Login AtprotoLogin
	mu    sync.Mutex
}

var tangledHandle = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)

// Handle is the connected account's, "" if there is none.
func (a *TangledAccount) Handle() (string, error) {
	if a == nil {
		return "", nil
	}
	raw, err := os.ReadFile(filepath.Join(a.Dir, "handle"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(raw), err
}

// connection is the connected account's handle, with its password's address
// for the engine; both "" if there is none.
func (a *TangledAccount) connection() (handle, address string, err error) {
	handle, err = a.Handle()
	if handle == "" || err != nil {
		return "", "", err
	}
	path, err := filepath.Abs(a.password(handle))
	return handle, "file://" + path, err
}

func (a *TangledAccount) password(handle string) string {
	return filepath.Join(a.Dir, handle+".password")
}

// Connect logs in, and only then replaces the account there was. The handle
// can be typed as people write it: " @Alice.example".
func (a *TangledAccount) Connect(ctx context.Context, handle, password string) error {
	handle = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(handle), "@")))
	password = strings.TrimSpace(password)
	if handle == "" || password == "" {
		return errLogin{"Enter both your handle and an app password."}
	}
	if !tangledHandle.MatchString(handle) {
		return errLogin{fmt.Sprintf("%q isn't a handle. One looks like alice.example.", handle)}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.Login.check(ctx, handle, password); err != nil {
		return err
	}
	return a.save(handle, password)
}

func (a *TangledAccount) save(handle, password string) error {
	if err := os.MkdirAll(a.Dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(a.Dir, 0o700); err != nil {
		return err
	}
	if err := writePrivate(a.password(handle), password); err != nil {
		return err
	}
	if err := writePrivate(filepath.Join(a.Dir, "handle"), handle); err != nil {
		return err
	}
	return a.forget(handle)
}

// Remove disconnects the account and deletes its password.
func (a *TangledAccount) Remove() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := os.Remove(filepath.Join(a.Dir, "handle")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return a.forget("")
}

// forget deletes every password but handle's.
func (a *TangledAccount) forget(handle string) error {
	files, err := filepath.Glob(filepath.Join(a.Dir, "*.password"))
	for _, file := range files {
		if handle == "" || file != a.password(handle) {
			err = errors.Join(err, os.Remove(file))
		}
	}
	return err
}

// writePrivate replaces a file in one go, readable by this user alone.
func writePrivate(path, text string) error {
	// Mode 600, and a name forget deletes if fab dies before the rename.
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*.password")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(text)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// AtprotoLogin checks an app password of an AT Protocol account, which one on
// Tangled is, by logging in to the account's own server.
//
// Where that is comes from the identity itself: the handle's domain names the
// account, and the account's public record names its server. Whoever answered
// that in their place would be sent the password.
type AtprotoLogin struct {
	// HTTP and LookupTXT stand in for the network. Default: it.
	HTTP      http.RoundTripper
	LookupTXT func(ctx context.Context, name string) ([]string, error)
}

// errLogin is why an account can't be connected, for the owner.
type errLogin struct{ why string }

func (e errLogin) Error() string { return e.why }

// errUnreachable is one that may work later.
type errUnreachable struct {
	what string
	err  error
}

func (e errUnreachable) Error() string { return fmt.Sprintf("Can't reach %s: %v", e.what, e.err) }

const plcDirectory = "https://plc.directory"

var (
	plcDID = regexp.MustCompile(`^did:plc:[a-z2-7]{24}$`)
	webDID = regexp.MustCompile(`^did:web:([a-z0-9-]+(?:\.[a-z0-9-]+)+)$`)
)

func (l AtprotoLogin) check(ctx context.Context, handle, password string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	did, err := l.resolve(ctx, handle)
	if err != nil {
		return err
	}
	server, err := l.server(ctx, handle, did)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"identifier": did, "password": password})
	status, raw, err := l.request(ctx, "POST", server+"/xrpc/com.atproto.server.createSession", "", body)
	if err != nil {
		return errUnreachable{handle + "'s account server", err}
	}
	switch {
	case status == http.StatusBadRequest || status == http.StatusUnauthorized:
		return errLogin{fmt.Sprintf("%s's account server refused this app password.", handle)}
	case status != http.StatusOK:
		return errUnreachable{handle + "'s account server", fmt.Errorf("it answered %d", status)}
	}
	var session struct{ DID, RefreshJwt string }
	if json.Unmarshal(raw, &session) != nil || session.DID != did {
		return errUnreachable{handle + "'s account server", errors.New("it gave an unexpected answer")}
	}
	// Only a courtesy: the session ends by itself too.
	l.request(ctx, "POST", server+"/xrpc/com.atproto.server.deleteSession", session.RefreshJwt, nil)
	return nil
}

// resolve is the DID that the handle's domain names, in DNS or on its site.
func (l AtprotoLogin) resolve(ctx context.Context, handle string) (string, error) {
	lookup := l.LookupTXT
	if lookup == nil {
		lookup = net.DefaultResolver.LookupTXT
	}
	records, dnsErr := lookup(ctx, "_atproto."+handle)
	for _, record := range records {
		if did, ok := strings.CutPrefix(record, "did="); ok {
			return did, nil
		}
	}
	status, raw, webErr := l.request(ctx, "GET", "https://"+handle+"/.well-known/atproto-did", "", nil)
	if did := strings.TrimSpace(string(raw)); webErr == nil && status == http.StatusOK && strings.HasPrefix(did, "did:") {
		return did, nil
	}
	var said *net.DNSError
	if dnsErr != nil && !(errors.As(dnsErr, &said) && said.IsNotFound) {
		return "", errUnreachable{"DNS to look up " + handle, dnsErr}
	}
	return "", unknownHandle(handle)
}

func unknownHandle(handle string) error {
	return errLogin{fmt.Sprintf("There is no account called %s. Check the handle.", handle)}
}

// server is the account server in did's public record, which has to name the
// handle back.
func (l AtprotoLogin) server(ctx context.Context, handle, did string) (string, error) {
	record := ""
	if plcDID.MatchString(did) {
		record = plcDirectory + "/" + did
	} else if m := webDID.FindStringSubmatch(did); m != nil {
		record = "https://" + m[1] + "/.well-known/did.json"
	} else {
		return "", errLogin{fmt.Sprintf("%s names an account Fab can't look up: %q", handle, truncate(did, 100))}
	}
	status, raw, err := l.request(ctx, "GET", record, "", nil)
	if err == nil && status != http.StatusOK && status != http.StatusNotFound && status != http.StatusGone {
		err = fmt.Errorf("it answered %d", status)
	}
	if err != nil {
		return "", errUnreachable{"the public record of " + handle, err}
	}
	var doc struct {
		ID          string
		AlsoKnownAs []string
		Service     []struct {
			ID              string
			ServiceEndpoint any // a server's is a string
		}
	}
	if json.Unmarshal(raw, &doc) != nil || doc.ID != did || !slices.ContainsFunc(doc.AlsoKnownAs, func(name string) bool { return strings.EqualFold(name, "at://"+handle) }) {
		return "", unknownHandle(handle)
	}
	for _, s := range doc.Service {
		if s.ID != "#atproto_pds" && s.ID != did+"#atproto_pds" {
			continue
		}
		endpoint, _ := s.ServiceEndpoint.(string)
		u, err := url.Parse(endpoint)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" {
			return "", errLogin{fmt.Sprintf("%s's account server is %q, which isn't an HTTPS address.", handle, truncate(endpoint, 100))}
		}
		return "https://" + u.Host, nil
	}
	return "", errLogin{handle + " has no account server."}
}

// request never follows a redirect with a password or a token.
func (l AtprotoLogin) request(ctx context.Context, method, address, token string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	client := http.Client{Transport: l.HTTP, Timeout: 10 * time.Second}
	if method != "GET" {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, raw, err
}

type tangledStatus struct {
	Handle    string `json:"handle"`
	Connected bool   `json:"connected"`
}

func (r *Runner) tangledStatus() (tangledStatus, error) {
	if r == nil {
		return tangledStatus{}, nil
	}
	handle, err := r.Tangled.Handle()
	return tangledStatus{Handle: handle, Connected: handle != ""}, err
}

// ownersAccount refuses an account to a chief or builder, as ownersSwitch
// does Keep going.
func (s *server) ownersAccount(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("X-Fab-Persistent") != "" || r.Header.Get("X-Fab-Client") != "" || r.Header.Get("X-Fab-Writer") != "" {
		httpError(w, http.StatusForbidden, errors.New("only the owner can change accounts, in fab's Settings"))
		return false
	}
	if s.r.Tangled == nil {
		httpError(w, http.StatusServiceUnavailable, errors.New("this fab keeps no accounts"))
		return false
	}
	return true
}

func (s *server) connectTangled(w http.ResponseWriter, r *http.Request) {
	if !s.ownersAccount(w, r) {
		return
	}
	var in struct{ Handle, Password string }
	if !readBody(w, r, &in) {
		return
	}
	if err := s.r.Tangled.Connect(r.Context(), in.Handle, in.Password); err != nil {
		status := http.StatusInternalServerError
		if errors.As(err, new(errLogin)) {
			status = http.StatusBadRequest
		} else if errors.As(err, new(errUnreachable)) {
			status = http.StatusBadGateway
		}
		httpError(w, status, err)
		return
	}
	s.sayTangled(w)
}

func (s *server) removeTangled(w http.ResponseWriter, r *http.Request) {
	if !s.ownersAccount(w, r) {
		return
	}
	if err := s.r.Tangled.Remove(); err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	s.sayTangled(w)
}

func (s *server) sayTangled(w http.ResponseWriter) {
	status, err := s.r.tangledStatus()
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tangled": status})
}
