package fab

import (
	"bufio"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Metadata belongs to the revision, not to the shared bytes.
type FileRef struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Type    string `json:"type"`
	Caption string `json:"caption,omitempty"`
	SHA256  string `json:"sha256"`
}

const (
	maxFileSize  = 64 << 20
	maxFileBatch = 128 << 20
)

type fileBatch struct {
	data   io.ReaderAt
	refs   []FileRef
	digest [sha256.Size]byte
}

// One compact JSON manifest line, then exactly the listed bytes in order.
// No SQLite write lock while receiving the request. Unlink the spool before
// writing anything so even a killed server can't leave private files behind.
func (s *server) uploadNote(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Content-Type") != "application/octet-stream" {
		httpError(w, 415, errors.New("expected a binary note upload"))
		return
	}
	f, err := os.CreateTemp("", "fab-note-")
	if err != nil {
		storeError(w, err)
		return
	}
	defer f.Close()
	if err := os.Remove(f.Name()); err != nil {
		storeError(w, err)
		return
	}
	in, err := readFileBatch(r.Body, f)
	if err != nil {
		httpError(w, 400, err)
		return
	}
	s.saveNote(w, r, in)
}

func readFileBatch(body io.Reader, f *os.File) (NoteInput, error) {
	var m struct {
		Note  NoteInput
		Files []struct {
			Name, Caption string
			Size          *int64
		}
		Previews []FileRef
	}
	h := sha256.New()
	r := bufio.NewReaderSize(io.TeeReader(body, h), 1<<20)
	line, err := r.ReadSlice('\n')
	if err != nil || !utf8.Valid(line) || json.Unmarshal(line, &m) != nil || m.Note.Uploads != nil || m.Note.Images != nil {
		return NoteInput{}, errors.New("invalid upload manifest (one JSON line, max 1 MiB)")
	}
	if len(m.Files) > 16 || len(m.Previews) > 16 || (m.Files == nil && m.Previews == nil) {
		return NoteInput{}, errors.New("supply up to 16 files and 16 previews")
	}
	var total int64
	var refs []FileRef
	if m.Files != nil {
		refs = make([]FileRef, len(m.Files))
	}
	for i, file := range m.Files {
		if file.Size == nil {
			return NoteInput{}, errors.New("file size required")
		}
		refs[i] = FileRef{Name: file.Name, Caption: file.Caption, Size: *file.Size}
		ref := &refs[i]
		name := ref.Name
		if strings.TrimSpace(name) == "" || name == "." || name == ".." || len(name) > 255 || strings.ContainsAny(name, `/\`) || strings.IndexFunc(name, unicode.IsControl) >= 0 || len(ref.Caption) > 512 {
			return NoteInput{}, errors.New("invalid filename or caption")
		}
		if ref.Size < 0 || ref.Size > maxFileSize || total+ref.Size > maxFileBatch {
			return NoteInput{}, errors.New("file limit 64 MiB each, 128 MiB total")
		}
		total += ref.Size
		digest := sha256.New()
		prefix, err := r.Peek(int(min(512, ref.Size)))
		if err != nil {
			return NoteInput{}, errors.New("short file upload")
		}
		ref.Type = http.DetectContentType(prefix)
		if _, err := io.CopyN(io.MultiWriter(f, digest), r, ref.Size); err != nil {
			return NoteInput{}, fmt.Errorf("receiving file: %w", err)
		}
		ref.SHA256 = fmt.Sprintf("%x", digest.Sum(nil))
	}
	if m.Previews != nil {
		m.Note.Uploads = []ImageUpload{}
	}
	for _, p := range m.Previews {
		if p.Size <= 0 || p.Size > MaxAttachmentSize {
			return NoteInput{}, errors.New("invalid preview size")
		}
		data := make([]byte, p.Size)
		if _, err := io.ReadFull(r, data); err != nil {
			return NoteInput{}, errors.New("short image upload")
		}
		m.Note.Uploads = append(m.Note.Uploads, ImageUpload{Type: p.Type, Caption: p.Caption, Data: data})
	}
	if _, err := r.ReadByte(); err != io.EOF {
		return NoteInput{}, errors.New("unexpected end or trailing upload data")
	}
	m.Note.batch = &fileBatch{data: f, refs: refs, digest: [sha256.Size]byte(h.Sum(nil))}
	return m.Note, nil
}

func (s *server) noteFile(w http.ResponseWriter, r *http.Request) {
	seq, link := parseCitation(r.PathValue("citation"))
	index, err := strconv.Atoi(r.PathValue("index"))
	if seq == 0 || link.Image != 0 || err != nil || index < 1 || index > 16 {
		httpError(w, 400, errors.New("expected a revision citation and one-based file number"))
		return
	}
	var meta []byte
	err = s.st.db.QueryRowContext(r.Context(), `SELECT json_extract(record,?) FROM note_revisions WHERE seq=? AND rev=?`, fmt.Sprintf("$.files[%d]", index-1), seq, link.Rev).Scan(&meta)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && meta == nil) {
		storeError(w, ErrNotFound)
		return
	}
	if err != nil {
		storeError(w, err)
		return
	}
	var ref FileRef
	if err := json.Unmarshal(meta, &ref); err != nil {
		storeError(w, err)
		return
	}
	data, err := s.st.blobs.bucket.NewReader(r.Context(), ref.SHA256, nil)
	if err != nil {
		storeError(w, err)
		return
	}
	defer data.Close()
	if data.Size() != ref.Size {
		storeError(w, errors.New("wrong private blob size"))
		return
	}
	privateHeaders(w)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(ref.Size, 10))
	// Keep filename for curl -OJ on ordinary ASCII names. FormatMediaType
	// uses filename* for non-ASCII; force it for literal percent escapes
	// too, since browsers may decode them in a plain filename parameter.
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": ref.Name})
	if strings.Contains(ref.Name, "%") {
		name := strings.ReplaceAll(url.QueryEscape(ref.Name), "+", "%20")
		disposition = "attachment; filename*=UTF-8''" + name
	}
	w.Header().Set("Content-Disposition", disposition)
	if _, err := io.CopyN(w, data, ref.Size); err != nil {
		panic(http.ErrAbortHandler)
	}
}
