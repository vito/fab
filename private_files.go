package fab

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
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
	chunkSize    = 256 << 10
)

// Keep chunks in the same transaction and backup as their only roots:
// note revisions (including history). Moving a scope preserves those rows.
const privateFileSchema = `
CREATE TABLE IF NOT EXISTS private_file_chunks (
 sha256 TEXT NOT NULL,
 part INTEGER NOT NULL,
 data BLOB NOT NULL,
 PRIMARY KEY(sha256,part)
) WITHOUT ROWID;
CREATE TRIGGER IF NOT EXISTS collect_note_files AFTER DELETE ON note_revisions
WHEN json_array_length(old.record,'$.files') > 0 BEGIN
 DELETE FROM private_file_chunks WHERE sha256 IN (
   SELECT value ->> 'sha256' FROM json_each(old.record,'$.files')
   EXCEPT SELECT f.value ->> 'sha256' FROM note_revisions n,json_each(n.record,'$.files') f
 );
END;
`

type fileBatch struct {
	data   *os.File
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
		Note     NoteInput
		Files    []FileRef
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
	for i := range m.Files {
		ref := &m.Files[i]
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
	m.Note.batch = &fileBatch{data: f, refs: m.Files, digest: [sha256.Size]byte(h.Sum(nil))}
	return m.Note, nil
}

func (b *fileBatch) store(ctx context.Context, tx *sql.Tx) ([]FileRef, error) {
	var offset int64
	buf := make([]byte, chunkSize)
	for _, ref := range b.refs {
		file := io.NewSectionReader(b.data, offset, ref.Size)
		offset += ref.Size
		var stored bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM private_file_chunks WHERE sha256=?)`, ref.SHA256).Scan(&stored); err != nil {
			return nil, err
		}
		if stored {
			continue
		}
		// Even an empty file has a first chunk.
		for part, left := 0, ref.Size; part == 0 || left > 0; part++ {
			chunk := buf[:min(left, chunkSize)]
			if _, err := io.ReadFull(file, chunk); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO private_file_chunks VALUES(?,?,?)`, ref.SHA256, part, chunk); err != nil {
				return nil, err
			}
			left -= int64(len(chunk))
		}
	}
	return b.refs, nil
}

// Resolve and stream in one SQLite snapshot, even if a deletion races us.
func (s *server) noteFile(w http.ResponseWriter, r *http.Request) {
	seq, link := parseCitation(r.PathValue("citation"))
	index, err := strconv.Atoi(r.PathValue("index"))
	if seq == 0 || link.Image != 0 || err != nil || index < 1 || index > 16 {
		httpError(w, 400, errors.New("expected a revision citation and one-based file number"))
		return
	}
	rows, err := s.st.db.QueryContext(r.Context(), `SELECT json_extract(n.record,?1), c.data
		FROM note_revisions n CROSS JOIN private_file_chunks c
		WHERE n.seq=?2 AND n.rev=?3 AND c.sha256=json_extract(n.record,?1 || '.sha256')
		ORDER BY c.sha256,c.part`, fmt.Sprintf("$.files[%d]", index-1), seq, link.Rev)
	if err != nil {
		storeError(w, err)
		return
	}
	defer rows.Close()
	started := false
	for rows.Next() {
		var meta, chunk []byte
		if err := rows.Scan(&meta, &chunk); err != nil {
			panic(http.ErrAbortHandler)
		}
		if !started {
			var ref FileRef
			if err := json.Unmarshal(meta, &ref); err != nil {
				storeError(w, err)
				return
			}
			privateHeaders(w)
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", strconv.FormatInt(ref.Size, 10))
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": ref.Name}))
			started = true
		}
		if _, err := w.Write(chunk); err != nil {
			return
		}
	}
	if rows.Err() != nil {
		panic(http.ErrAbortHandler)
	}
	if !started {
		storeError(w, ErrNotFound)
	}
}
