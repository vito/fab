package fab

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"slices"
	"strings"
)

// Private images never enter the filesystem used by delivery. References are
// snapshots, including the caption; the random id names only immutable bytes.
type ImageRef struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Caption string `json:"caption"`
}

type ImageUpload struct {
	Data    []byte `json:"data"`
	Type    string `json:"type"`
	Caption string `json:"caption"`
}

const privateImageSchema = `
CREATE TABLE IF NOT EXISTS private_images (
 id TEXT PRIMARY KEY,
 digest BLOB NOT NULL UNIQUE,
 mime TEXT NOT NULL,
 data BLOB NOT NULL
);
-- No standalone uploads. Each write creates a durable root in the same
-- transaction. A proposal can only reference its own turn history or base.
-- Refresh existing installations too. A queued steer already owns the
-- references, before the factory can copy them into its workstream state.
BEGIN IMMEDIATE;
DROP VIEW IF EXISTS referenced_images;
CREATE VIEW referenced_images AS
 SELECT i.value ->> 'id' AS id FROM conversation_turns t, json_each(t.images) i
 UNION ALL SELECT i.value ->> 'id' FROM note_revisions n, json_each(n.record,'$.images') i
 UNION ALL SELECT i.value ->> 'id' FROM events e, json_each(e.body,'$.images') i WHERE e.kind='steer'
 UNION ALL SELECT i.value ->> 'id' FROM workstreams w, json_each(w.state,'$.workstream.images') i
 UNION ALL SELECT i.value ->> 'id' FROM conversation_proposals p, json_each(p.record,'$.note.images') i
 UNION ALL SELECT i.value ->> 'id' FROM conversation_proposals p, json_each(p.record,'$.base.images') i
 UNION ALL SELECT i.value ->> 'id' FROM conversation_proposals p, json_each(p.record,'$.steer.images') i
 UNION ALL SELECT i.value ->> 'id' FROM proposal_versions v, json_each(v.record,'$.note.images') i
 UNION ALL SELECT i.value ->> 'id' FROM proposal_versions v, json_each(v.record,'$.steer.images') i;
CREATE TRIGGER IF NOT EXISTS collect_turn_images AFTER DELETE ON conversation_turns WHEN old.images != '[]' BEGIN
 DELETE FROM private_images WHERE id IN (SELECT value ->> 'id' FROM json_each(old.images)) AND id NOT IN referenced_images;
END;
DROP TRIGGER IF EXISTS collect_proposal_images;
CREATE TRIGGER collect_proposal_images AFTER DELETE ON conversation_proposals BEGIN
 DELETE FROM proposal_versions WHERE proposal=old.seq;
 DELETE FROM proposal_seen WHERE proposal=old.seq;
 DELETE FROM private_images WHERE id NOT IN referenced_images;
END;
COMMIT;`

func storeImages(ctx context.Context, tx *sql.Tx, uploads []ImageUpload) ([]ImageRef, error) {
	refs := make([]ImageRef, 0, len(uploads))
	if len(uploads) > 16 {
		return nil, ErrInvalidNote{"at most 16 private images"}
	}
	for _, u := range uploads {
		if len(u.Data) == 0 || len(u.Data) > MaxAttachmentSize || len(u.Caption) > 512 || (u.Type != "image/png" && u.Type != "image/jpeg") || http.DetectContentType(u.Data) != u.Type {
			return nil, ErrInvalidNote{"expected PNG or JPEG, at most 5 MiB and 512 caption bytes"}
		}
		cfg, _, err := image.DecodeConfig(bytes.NewReader(u.Data))
		if err != nil || int64(cfg.Width)*int64(cfg.Height) > 24000000 {
			return nil, ErrInvalidNote{"invalid image or over 24 megapixels"}
		}
		if _, _, err = image.Decode(bytes.NewReader(u.Data)); err != nil {
			return nil, ErrInvalidNote{"invalid image"}
		}
		digest := sha256.Sum256(u.Data)
		if _, err = tx.ExecContext(ctx, `INSERT INTO private_images VALUES(?,?,?,?) ON CONFLICT(digest) DO NOTHING`, rand.Text(), digest[:], u.Type, u.Data); err != nil {
			return nil, err
		}
		ref := ImageRef{Type: u.Type, Caption: u.Caption}
		if err = tx.QueryRowContext(ctx, `SELECT id FROM private_images WHERE digest=?`, digest[:]).Scan(&ref.ID); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

func checkImages(ctx context.Context, tx *sql.Tx, refs []ImageRef) error {
	if len(refs) > 16 {
		return ErrInvalidNote{"at most 16 private images"}
	}
	for i, ref := range refs {
		var mime string
		err := tx.QueryRowContext(ctx, `SELECT mime FROM private_images WHERE id=?`, ref.ID).Scan(&mime)
		if err == sql.ErrNoRows || len(ref.Caption) > 512 || (ref.Type != "" && ref.Type != mime) {
			return ErrInvalidNote{"invalid image reference or caption"}
		}
		if err != nil {
			return err
		}
		refs[i].Type = mime
	}
	return nil
}

func checkSteerImages(ctx context.Context, tx *sql.Tx, conversation string, turn int, images []ImageRef) error {
	if err := checkImageTurn(ctx, tx, conversation, turn); err != nil {
		return err
	}
	return checkImageRefs(ctx, tx, conversation, nil, images)
}

func checkImageTurn(ctx context.Context, tx *sql.Tx, conversation string, turn int) error {
	var current int
	var state string
	err := tx.QueryRowContext(ctx, `SELECT turn,state FROM conversation_turns WHERE id=? ORDER BY turn DESC LIMIT 1`, conversation).Scan(&current, &state)
	if err == sql.ErrNoRows {
		return ErrInvalidNote{"images require the current conversation"}
	}
	if err != nil {
		return err
	}
	if current != turn || !(threadSummary{State: state}).active() {
		return errBusy
	}
	return nil
}

// A note may reuse images from its current revision. Every other reference
// must come from the owner's turns in this conversation.
func checkImageRefs(ctx context.Context, tx *sql.Tx, conversation string, base *Note, images []ImageRef) error {
	if err := checkImages(ctx, tx, images); err != nil {
		return err
	}
	for _, img := range images {
		if base != nil && slices.ContainsFunc(base.Images, func(b ImageRef) bool { return b.ID == img.ID }) {
			continue
		}
		if conversation == "" {
			return ErrInvalidNote{"new images require the current conversation"}
		}
		if err := checkOwnerImage(ctx, tx, conversation, img.ID); err != nil {
			return err
		}
	}
	return nil
}

func checkOwnerImage(ctx context.Context, tx *sql.Tx, conversation, image string) error {
	var submitted bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_turns t,json_each(t.images) i WHERE t.id=? AND i.value ->> 'id'=?)`, conversation, image).Scan(&submitted); err != nil {
		return err
	}
	if !submitted {
		return ErrInvalidNote{"image not submitted in this conversation"}
	}
	return nil
}

func imageSummary(images []ImageRef) string {
	if len(images) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, " · %d image(s)", len(images))
	for i, img := range images {
		if img.Caption != "" {
			fmt.Fprintf(&b, " · %d: %s", i+1, strings.Join(strings.Fields(img.Caption), " "))
		}
	}
	return b.String()
}

// Base64 exists only inside the bounded HTTP upload, never in a transcript,
// note, feed, or model-facing string. Reject trailing or truncated requests.
func readImageBody(w http.ResponseWriter, r *http.Request, dest any) bool {
	body := http.MaxBytesReader(w, r.Body, 110<<20)
	raw, err := io.ReadAll(body)
	if err != nil {
		httpError(w, 400, err)
		return false
	}
	// Keep the normal 1 MiB request budget for everything other than
	// pixels. The larger limit only makes room for image transport.
	if len(raw) > 1<<20 {
		var envelope struct {
			Uploads []struct{ Data string }
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			httpError(w, 400, err)
			return false
		}
		remaining := len(raw)
		for _, upload := range envelope.Uploads {
			remaining -= len(upload.Data)
		}
		if remaining > 1<<20 {
			httpError(w, http.StatusRequestEntityTooLarge, fmt.Errorf("request exceeds 1 MiB excluding images"))
			return false
		}
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		httpError(w, 400, err)
		return false
	}
	return true
}

func (s *server) privateImage(w http.ResponseWriter, r *http.Request) {
	var mime string
	var data []byte
	err := s.st.db.QueryRowContext(r.Context(), `SELECT mime,data FROM private_images WHERE id=?`, r.PathValue("id")).Scan(&mime, &data)
	if err == sql.ErrNoRows {
		err = ErrNotFound
	}
	if err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("Content-Type", mime)
	privateHeaders(w)
	w.Write(data)
}

func privateHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
}
