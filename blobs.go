package fab

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"gocloud.dev/blob"
	"gocloud.dev/blob/fileblob"
)

// The bucket holds only immutable bytes. Flat, lowercase SHA-256 keys
// need no path escaping or per-upload directory creation in fileblob.
type privateBlobs struct {
	bucket *blob.Bucket
	dir    string
}

func openBlobs(home string) (*privateBlobs, error) {
	dir := filepath.Join(home, "blobs")
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("expected a private directory (0700): %s", dir)
	}
	// Persist the bucket directory entry, even on retry after a failed sync.
	if err := syncDir(home); err != nil {
		return nil, err
	}
	bucket, err := fileblob.OpenBucket(dir, &fileblob.Options{
		NoTempDir: true, Metadata: fileblob.MetadataDontWrite,
	})
	if err != nil {
		return nil, err
	}
	return &privateBlobs{bucket, dir}, nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// publish runs inside the immediate note transaction. Failure (including
// rollback after publish) can leak an orphan, never a committed reference.
func (b *privateBlobs) publish(ctx context.Context, batch *fileBatch) error {
	var offset int64
	for _, ref := range batch.refs {
		data := io.NewSectionReader(batch.data, offset, ref.Size)
		offset += ref.Size
		exists, err := b.bucket.Exists(ctx, ref.SHA256)
		if err != nil {
			return err
		}
		if exists {
			// An earlier write may have failed between rename and directory
			// sync. Don't trust an orphan on the strength of its name alone.
			r, err := b.bucket.NewReader(ctx, ref.SHA256, nil)
			if err != nil {
				return err
			}
			h := sha256.New()
			n, err := io.Copy(h, io.LimitReader(r, ref.Size+1))
			r.Close()
			if err != nil {
				return err
			}
			if n != ref.Size || fmt.Sprintf("%x", h.Sum(nil)) != ref.SHA256 {
				return fmt.Errorf("corrupt private blob %s", ref.SHA256)
			}
		} else if err := b.write(ctx, ref, data); err != nil {
			return err
		}
	}
	// fileblob's Close renames but doesn't sync the directory. This also
	// covers reused objects and must succeed before committing SQLite.
	if len(batch.refs) > 0 {
		return syncDir(b.dir)
	}
	return nil
}

func (b *privateBlobs) write(ctx context.Context, ref FileRef, data io.Reader) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var temp *os.File
	w, err := b.bucket.NewWriter(ctx, ref.SHA256, &blob.WriterOptions{
		IfNotExist: true, DisableContentTypeDetection: true,
		BeforeWrite: func(as func(any) bool) error {
			if !as(&temp) {
				return errors.New("missing fileblob temporary file")
			}
			return temp.Chmod(0600)
		},
	})
	if err != nil {
		return err
	}
	// Hide blob.Writer.ReadFrom: it counts bytes read even if the last
	// write failed. Count writes and check the error independently.
	n, err := io.Copy(struct{ io.Writer }{w}, io.LimitReader(data, ref.Size))
	if err == nil && n != ref.Size {
		err = io.ErrUnexpectedEOF
	}
	// Content detection is disabled so even empty writes have a temp
	// file and no data is buffered until Close. Sync *before* rename.
	if err == nil {
		err = temp.Sync()
	}
	if err != nil {
		cancel() // discard the temp file rather than publishing a prefix
		_ = w.Close()
		return err
	}
	return w.Close()
}

var blobName = regexp.MustCompile(`^[a-f0-9]{64}(\.[a-f0-9]+\.tmp)?$`)

// PruneNoteFiles runs only at operator request on startup, under the same
// home lock as backup, before accepting requests. The immediate transaction
// excludes publishers through the entire scan, including temp file removal.
func (s *Store) PruneNoteFiles() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT DISTINCT f.value ->> 'sha256'
		FROM note_revisions n, json_each(n.record,'$.files') f`)
	if err != nil {
		return err
	}
	defer rows.Close()
	live := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return err
		}
		live[key] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.blobs.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if key := e.Name(); e.Type().IsRegular() && blobName.MatchString(key) && !live[key] {
			if err := s.blobs.bucket.Delete(context.Background(), key); err != nil {
				return err
			}
		}
	}
	return syncDir(s.blobs.dir)
}
