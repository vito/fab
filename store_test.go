package fab

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// syncFrom lists the fake engine and syncs the result, as fab does.
func syncFrom(t *testing.T, client *Client, st *Store, now time.Time) SyncResult {
	t.Helper()
	ctx := context.Background()
	archives, err := client.Archives(ctx)
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.Sync(ctx, archives, client.Self, now)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func byID(t *testing.T, st *Store) map[string]Session {
	t.Helper()
	sessions, err := st.List(context.Background(), Query{})
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]Session{}
	for _, s := range sessions {
		m[s.TraceID] = s
	}
	return m
}

func TestSyncDurability(t *testing.T) {
	fe, client := newFakeEngine(t)
	st := openTestStore(t)
	t0 := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	a, b, c := manifest(1, "a"), manifest(2, "b"), manifest(3, "c")

	fe.set(a, b, c)
	res := syncFrom(t, client, st, t0)
	want := SyncResult{Listed: 3, New: 3, Total: 3}
	if res != want {
		t.Fatalf("first sync: got %+v, want %+v", res, want)
	}

	// c expires: it stays indexed, marked gone.
	t1 := t0.Add(time.Minute)
	fe.set(a, b)
	res = syncFrom(t, client, st, t1)
	want = SyncResult{Listed: 2, Gone: 1, Total: 3, TotalGone: 1}
	if res != want {
		t.Fatalf("after expiry: got %+v, want %+v", res, want)
	}
	s := byID(t, st)
	if s[c.TraceID].GoneAt == nil || !s[c.TraceID].GoneAt.Equal(t1) {
		t.Fatalf("c gone_at = %v, want %v", s[c.TraceID].GoneAt, t1)
	}
	if s[c.TraceID].Title != "c" || !s[c.TraceID].LastSeen.Equal(t0) {
		t.Fatalf("c lost its record: %+v", s[c.TraceID])
	}

	// Still gone on the next sync: gone_at keeps the first time it was missed.
	fe.set(a, b)
	syncFrom(t, client, st, t1.Add(time.Minute))
	if s := byID(t, st); !s[c.TraceID].GoneAt.Equal(t1) {
		t.Fatalf("c gone_at moved to %v", s[c.TraceID].GoneAt)
	}

	// c reappears: gone_at clears, first_seen is kept.
	t3 := t0.Add(3 * time.Minute)
	fe.set(a, b, c)
	res = syncFrom(t, client, st, t3)
	want = SyncResult{Listed: 3, Reappeared: 1, Total: 3}
	if res != want {
		t.Fatalf("after reappearing: got %+v, want %+v", res, want)
	}
	s = byID(t, st)
	if s[c.TraceID].GoneAt != nil {
		t.Fatalf("c still gone: %v", s[c.TraceID].GoneAt)
	}
	if !s[c.TraceID].FirstSeen.Equal(t0) || !s[c.TraceID].LastSeen.Equal(t3) {
		t.Fatalf("c seen times: first %v last %v", s[c.TraceID].FirstSeen, s[c.TraceID].LastSeen)
	}

	// The engine is wiped: everything is gone, nothing is deleted.
	fe.set()
	res = syncFrom(t, client, st, t0.Add(4*time.Minute))
	want = SyncResult{Listed: 0, Gone: 3, Total: 3, TotalGone: 3}
	if res != want {
		t.Fatalf("after wipe: got %+v, want %+v", res, want)
	}
	if n := len(byID(t, st)); n != 3 {
		t.Fatalf("index holds %d sessions after wipe, want 3", n)
	}
}

func TestSyncUpdates(t *testing.T) {
	fe, client := newFakeEngine(t)
	st := openTestStore(t)
	t0 := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)

	m := manifest(1, "")
	m.State = "active"
	m.ExpiresAt = nil
	fe.set(m)
	syncFrom(t, client, st, t0)

	m.Title = "Named later"
	m.State = "closed"
	closed := t0.Add(time.Hour)
	expires := closed.Add(7 * 24 * time.Hour)
	m.ClosedAt, m.ExpiresAt, m.SizeBytes = &closed, &expires, 42
	fe.set(m)
	syncFrom(t, client, st, t0.Add(time.Minute))

	s := byID(t, st)[m.TraceID]
	if s.Title != "Named later" || s.State != "closed" || s.SizeBytes != 42 {
		t.Fatalf("not updated: %+v", s)
	}
	if s.ClosedAt == nil || !s.ClosedAt.Equal(closed) || s.ExpiresAt == nil || !s.ExpiresAt.Equal(expires) {
		t.Fatalf("times not updated: %+v", s)
	}

	// A later listing without a title keeps the one we know.
	m.Title = ""
	fe.set(m)
	syncFrom(t, client, st, t0.Add(2*time.Minute))
	if s := byID(t, st)[m.TraceID]; s.Title != "Named later" {
		t.Fatalf("title lost: %q", s.Title)
	}
}

func TestSyncKeepsSelf(t *testing.T) {
	fe, client := newFakeEngine(t)
	st := openTestStore(t)
	t0 := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	a, self := manifest(1, "a"), manifest(2, "self")

	fe.set(a, self)
	syncFrom(t, client, st, t0)

	// The engine omits the caller's own session from its listing.
	client.Self = self.TraceID
	fe.set(a)
	res := syncFrom(t, client, st, t0.Add(time.Minute))
	if res.Gone != 0 || res.TotalGone != 0 {
		t.Fatalf("caller's own session marked gone: %+v", res)
	}
	if s := byID(t, st)[self.TraceID]; s.GoneAt != nil {
		t.Fatalf("self gone_at = %v", s.GoneAt)
	}
}

func TestListUnicodeQuery(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if _, err := st.Sync(ctx, []Manifest{manifest(1, "Über Fix"), manifest(2, "ÉCOLE")}, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{"über": "Über Fix", "école": "ÉCOLE"} {
		got, err := st.List(ctx, Query{Q: q})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Title != want {
			t.Errorf("q=%q: got %+v, want %q", q, got, want)
		}
	}
}

func TestConcurrentSyncs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fab.db")
	var ms []Manifest
	for i := range 300 {
		ms = append(ms, manifest(i, "s"))
	}
	ctx := context.Background()
	errs := make(chan error, 40)
	for range 2 {
		st, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		for range 20 {
			go func() {
				_, err := st.Sync(ctx, ms, "", time.Now())
				errs <- err
			}()
		}
	}
	for range 40 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

func TestSyncPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := st.Sync(ctx, []Manifest{manifest(1, "kept")}, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	st.Close()

	st, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sessions, err := st.List(ctx, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Title != "kept" {
		t.Fatalf("reopened index holds %+v", sessions)
	}
}
