package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestHistoryPersistsAndPagesBySequence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "private", "history #1.sqlite")
	now := time.Now().Truncate(time.Second)
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if _, err := store.Latest(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("empty history: got %v, want sql.ErrNoRows", err)
	}
	if runtime.GOOS != "windows" {
		for name, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
			info, err := os.Stat(name)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != want {
				t.Fatalf("%s mode = %o, want %o", name, got, want)
			}
		}
	}

	first := appendSnapshot(t, ctx, store, now, `{"usage":1}`)
	at := now.Add(123456789 * time.Nanosecond).In(time.FixedZone("offset", 3600))
	second := appendSnapshot(t, ctx, store, at, `{"usage":2}`)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	latest, err := reopened.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if latest.Seq != second || latest.At != at.UTC() || string(latest.Data) != `{"usage":2}` {
		t.Fatalf("unexpected latest record: %+v", latest)
	}
	third := appendSnapshot(t, ctx, reopened, now, `{"usage":3}`)
	if third != second+1 {
		t.Fatalf("sequence after reopen = %d, want %d", third, second+1)
	}
	records, err := reopened.After(ctx, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || records[0].Seq != first || records[1].Seq != second {
		t.Fatalf("unexpected first page: %+v", records)
	}
	records, err = reopened.After(ctx, second, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Seq != third {
		t.Fatalf("unexpected second page: %+v", records)
	}
}

func TestHistoryExpiresSnapshotsWithoutResettingSequence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "history.sqlite")
	now := time.Now()
	clock := func() time.Time { return now }
	store, err := open(path, maxBytes, clock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	first := appendSnapshot(t, ctx, store, now, `{}`)
	now = now.Add(retention + time.Second)
	if _, err := store.Latest(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expired history: got %v, want sql.ErrNoRows", err)
	}
	second := appendSnapshot(t, ctx, store, now, `{}`)
	if second != first+1 {
		t.Fatalf("sequence after expiry = %d, want %d", second, first+1)
	}
	assertStoredCount(t, ctx, store, 1)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	now = now.Add(retention + time.Second)
	reopened, err := open(path, maxBytes, clock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	assertStoredCount(t, ctx, reopened, 0)
	third := appendSnapshot(t, ctx, reopened, now, `{}`)
	if third != second+1 {
		t.Fatalf("sequence after reopening expired history = %d, want %d", third, second+1)
	}
}

func TestHistoryPrunesOldestToFitDiskBudget(t *testing.T) {
	const budget = 64 * 1024
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "history.sqlite")
	store, err := open(path, budget, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	data := `"` + strings.Repeat("a", 4096) + `"`
	var last int64
	for range 40 {
		last = appendSnapshot(t, ctx, store, time.Now(), data)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > budget {
			t.Fatalf("database size after sequence %d = %d, budget %d", last, info.Size(), budget)
		}
	}
	records, err := store.After(ctx, 0, 40)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) == 0 || records[0].Seq == 1 || records[len(records)-1].Seq != last {
		t.Fatalf("expected a retained suffix ending in sequence %d", last)
	}
	for i := range records {
		if want := last - int64(len(records)-1-i); records[i].Seq != want {
			t.Fatalf("record %d has sequence %d, want %d", i, records[i].Seq, want)
		}
	}

	// The value fits by itself in the nominal budget, but cannot fit with SQLite's overhead.
	oversized := json.RawMessage(`"` + strings.Repeat("a", budget-3) + `"`)
	if _, err := store.Append(ctx, time.Now(), oversized); err == nil {
		t.Fatal("oversized snapshot was stored")
	}
	assertStoredCount(t, ctx, store, len(records))
	latest, err := store.Latest(ctx)
	if err != nil || latest.Seq != last {
		t.Fatalf("failed append changed latest snapshot: sequence %d, error %v", latest.Seq, err)
	}
}

func appendSnapshot(t *testing.T, ctx context.Context, store *Store, at time.Time, data string) int64 {
	t.Helper()
	seq, err := store.Append(ctx, at, json.RawMessage(data))
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

func assertStoredCount(t *testing.T, ctx context.Context, store *Store, want int) {
	t.Helper()
	var count int
	if err := store.db.QueryRowContext(ctx, "SELECT count(*) FROM snapshots").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("stored snapshots = %d, want %d", count, want)
	}
}

func TestReaderDoesNotModifyHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "samples #1.db")
	ctx := t.Context()
	past := time.Now().Add(-48 * time.Hour)
	store, err := open(path, maxBytes, func() time.Time { return past })
	if err != nil {
		t.Fatal(err)
	}
	appendSnapshot(t, ctx, store, past, `{}`)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0440); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if rows, err := reader.After(ctx, 0, 10); err != nil || len(rows) != 0 {
		t.Fatalf("expired rows %v, error %v", rows, err)
	}
	var count int
	if err := reader.db.QueryRow("SELECT COUNT(*) FROM snapshots").Scan(&count); err != nil || count != 1 {
		t.Fatalf("history pruned: %d %v", count, err)
	}
	if _, err := reader.db.Exec("DELETE FROM snapshots"); err == nil {
		t.Fatal("reader allowed writes")
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0440 {
		t.Fatal("reader changed permissions")
	}
}

func TestDamagedHistoryIsSetAside(t *testing.T) {
	path := filepath.Join(t.TempDir(), "samples.db")
	damaged := strings.Repeat("this is not a database ", 100)
	for name, contents := range map[string]string{path: damaged, path + "-journal": "old journal"} {
		if err := os.WriteFile(name, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if seq := appendSnapshot(t, t.Context(), store, time.Now(), `{}`); seq != 1 {
		t.Fatalf("sequence %d", seq)
	}
	if raw, err := os.ReadFile(path + ".corrupt"); err != nil || string(raw) != damaged {
		t.Fatalf("the damaged file was not kept: %v", err)
	}
	if raw, _ := os.ReadFile(path + "-journal"); strings.Contains(string(raw), "old") {
		t.Fatal("the old journal could be applied to the new database")
	}
}

func TestOtherOpenFailuresKeepTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "samples.db")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil || Damaged(err) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestAppendAfterNeverGoesBack(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "samples.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, step := range []struct{ last, want int64 }{{0, 1}, {5, 6}, {2, 7}} {
		if seq, err := store.AppendAfter(t.Context(), step.last, time.Now(), json.RawMessage(`{}`)); err != nil || seq != step.want {
			t.Fatalf("after %d: got %d, %v", step.last, seq, err)
		}
	}
}
