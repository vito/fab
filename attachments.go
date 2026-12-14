package fab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Attachments are the images a builder's pull request plan references
// (`![after](tmp/after.png)` in a body): screenshots from its dev or QA
// loop, in its workspace. Builders' GitHub tools are read-only, so fab
// carries the bytes: the factory's planPullRequests tool uploads each one
// here, by workstream and the path the body names, and delivery fetches
// them into the container where gh attaches them (`gh pr create/edit
// --attach`, which uploads them and rewrites the references). Each new
// plan carries a separate set, so a failed revision cannot corrupt an
// earlier one. Files live under Runner.AttachmentsDir/<ws>/<path>, the
// workstream's path with its slashes as "~" (wsFile).

// MaxAttachmentSize caps one image.
const MaxAttachmentSize = 5 << 20

// attachmentTypes are the images fab carries, by extension, with the type
// their bytes must sniff as.
var attachmentTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
}

var attachmentPathRE = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*$`)

// ErrBadAttachment is an attachment fab refuses: not an image, too big, or
// a path that is not a plain relative one.
var ErrBadAttachment = errors.New("bad attachment")

// Attachment is an image fab keeps for a workstream.
type Attachment struct {
	Path   string `json:"path"`
	Type   string `json:"type"`
	Size   int    `json:"size"`
	SHA256 string `json:"sha256"`
}

// checkAttachmentPath refuses anything but a plain relative path to an
// image: no leading slash or dot, no "..", letters, digits and . _ - /.
func checkAttachmentPath(p string) (string, error) {
	if len(p) > 200 || !attachmentPathRE.MatchString(p) || strings.Contains(p, "..") || path.Clean(p) != p {
		return "", fmt.Errorf("%w: path %q must be relative, of letters, digits and . _ - /", ErrBadAttachment, p)
	}
	typ, ok := attachmentTypes[strings.ToLower(path.Ext(p))]
	if !ok {
		return "", fmt.Errorf("%w: %s is not a .png, .jpg, .gif or .webp image", ErrBadAttachment, p)
	}
	return typ, nil
}

func (r *Runner) attachmentFile(ctx context.Context, ws, p, version string) (string, error) {
	w, _, err := r.Store.Workstream(ctx, ws)
	if err != nil {
		return "", err
	}
	ws = w.filesID()
	if r.AttachmentsDir == "" {
		return "", errors.New("this fab keeps no attachments (no AttachmentsDir)")
	}
	if !validWSName(ws) {
		return "", fmt.Errorf("%w: workstream %q", ErrNotFound, ws)
	}
	root := filepath.Join(r.AttachmentsDir, wsFile(ws))
	if version != "" {
		if !validNonce.MatchString(version) {
			return "", ErrBadAttachment
		}
		root = filepath.Join(root, ".plans", version)
	}
	return filepath.Join(root, filepath.FromSlash(p)), nil
}

// PutAttachment keeps an image for ws at path, replacing any earlier one.
func (r *Runner) PutAttachment(ctx context.Context, ws, p string, data []byte) (Attachment, error) {
	return r.saveImage(ctx, ws, p, data, "")
}

func (r *Runner) saveImage(ctx context.Context, ws, p string, data []byte, version string) (Attachment, error) {
	typ, err := checkAttachmentPath(p)
	if err != nil {
		return Attachment{}, err
	}
	if len(data) == 0 || len(data) > MaxAttachmentSize {
		return Attachment{}, fmt.Errorf("%w: %s is %d bytes: at most %d", ErrBadAttachment, p, len(data), MaxAttachmentSize)
	}
	if got := http.DetectContentType(data); got != typ {
		return Attachment{}, fmt.Errorf("%w: %s is %s, not %s", ErrBadAttachment, p, got, typ)
	}
	file, err := r.attachmentFile(ctx, ws, p, version)
	if err != nil {
		return Attachment{}, err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return Attachment{}, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".upload-*")
	if err != nil {
		return Attachment{}, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return Attachment{}, err
	}
	if err := tmp.Close(); err != nil {
		return Attachment{}, err
	}
	if version != "" {
		if err := os.Link(tmp.Name(), file); err != nil {
			if !errors.Is(err, os.ErrExist) {
				return Attachment{}, err
			}
			old, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(old, data) {
				return Attachment{}, ErrBadAttachment
			}
		}
	} else if err := os.Rename(tmp.Name(), file); err != nil {
		return Attachment{}, err
	}
	sum := sha256.Sum256(data)
	return Attachment{Path: p, Type: typ, Size: len(data), SHA256: hex.EncodeToString(sum[:])}, nil
}

// OpenAttachment opens ws's image at path.
func (r *Runner) OpenAttachment(ws, p string) (*os.File, string, error) {
	return r.openImage(ws, p, "")
}

func (r *Runner) openImage(ws, p, version string) (*os.File, string, error) {
	typ, err := checkAttachmentPath(p)
	if err != nil {
		return nil, "", err
	}
	file, err := r.attachmentFile(context.Background(), ws, p, version)
	if err != nil {
		return nil, "", err
	}
	f, err := os.Open(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("%w: no attachment %s for %s", ErrNotFound, p, ws)
	}
	return f, typ, err
}

// putAttachment: POST /v1/workstreams/{ws}/attachments with
// {"path", "data": <base64>} (JSON, as every write to fab is).
func (s *server) putAttachment(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxAttachmentSize*2))
	var in struct{ Path, Data string }
	if err == nil {
		err = json.Unmarshal(body, &in)
	}
	if err != nil {
		httpError(w, http.StatusBadRequest, fmt.Errorf("body: %w", err))
		return
	}
	data, err := base64.StdEncoding.DecodeString(in.Data)
	if err != nil {
		httpError(w, http.StatusBadRequest, fmt.Errorf("data is not base64: %w", err))
		return
	}
	a, err := s.r.saveImage(r.Context(), r.PathValue("ws"), in.Path, data, r.URL.Query().Get("version"))
	if errors.Is(err, ErrBadAttachment) {
		httpError(w, http.StatusBadRequest, err)
		return
	} else if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a)
}

// getAttachment: GET /v1/workstreams/{ws}/attachments?path=<path>.
func (s *server) getAttachment(w http.ResponseWriter, r *http.Request) {
	f, typ, err := s.r.openImage(r.PathValue("ws"), r.URL.Query().Get("path"), r.URL.Query().Get("version"))
	if errors.Is(err, ErrBadAttachment) {
		httpError(w, http.StatusBadRequest, err)
		return
	} else if err != nil {
		storeError(w, err)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	io.Copy(w, f)
}
