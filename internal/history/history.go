package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
)

const (
	retention = 24 * time.Hour
	maxBytes  = 32 * 1024 * 1024
	pruneRows = 16
)

// UnsavedWarning is added to a sample that is only in memory.
const UnsavedWarning = "history could not be saved on this VM"

// Record is one stored snapshot. Seq increases for every committed append.
type Record struct {
	Seq  int64           `json:"seq"`
	At   time.Time       `json:"at"`
	Data json.RawMessage `json:"data"`
}

// Store keeps recent snapshots in a local SQLite database.
type Store struct {
	db       *sql.DB
	now      func() time.Time
	maxPages int64
	maxBytes int64
}

var errVacuumMode = errors.New("history database requires full auto-vacuum")

// Open creates or reopens a history database and removes expired snapshots.
// A damaged database is set aside and replaced, because a day of samples is
// worth less than an agent that cannot start.
func Open(path string) (*Store, error) {
	store, err := open(path, maxBytes, time.Now)
	if !Damaged(err) {
		return store, err
	}
	if e := SetAside(path); e != nil {
		return nil, errors.Join(err, e)
	}
	log.Printf("%v. The damaged file is now %s.corrupt and history starts over", err, path)
	return open(path, maxBytes, time.Now)
}

// Damaged reports whether an error means the database file itself is unusable.
func Damaged(err error) bool {
	if errors.Is(err, errVacuumMode) {
		return true
	}
	// The low byte of an extended result code is the primary code.
	const corrupt, notADatabase = 11, 26
	var failure *sqlite.Error
	return errors.As(err, &failure) && (failure.Code()&0xff == corrupt || failure.Code()&0xff == notADatabase)
}

// SetAside renames a closed database, replacing the one set aside before it.
// Its rollback journal must go too, or SQLite would apply it to the new file.
func SetAside(path string) error {
	for _, suffix := range []string{"", "-journal"} {
		if err := os.Rename(path+suffix, path+".corrupt"+suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// OpenReader never creates, initializes, prunes or changes permissions on the database.
func OpenReader(path string) (*Store, error) {
	db, err := connect(path, true)
	if err != nil {
		return nil, err
	}
	return &Store{db: db, now: time.Now}, nil
}

func open(path string, budget int64, now func() time.Time) (*Store, error) {
	db, err := connect(path, false)
	if err != nil {
		return nil, err
	}
	store := &Store{db: db, now: now, maxBytes: budget}
	if err := store.initialize(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize history database: %w", err)
	}
	return store, nil
}

func connect(path string, readOnly bool) (*sql.DB, error) {
	if path == "" {
		return nil, errors.New("history database path is empty")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve history database path: %w", err)
	}
	if !readOnly {
		if err := prepareFile(path); err != nil {
			return nil, fmt.Errorf("prepare history database: %w", err)
		}
	}
	uriPath := filepath.ToSlash(path)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	uri := url.URL{Scheme: "file", Path: uriPath, RawQuery: "_pragma=busy_timeout(5000)"}
	if readOnly {
		uri.RawQuery += "&mode=ro"
	}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, fmt.Errorf("open history database: %w", err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func prepareFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(file.Chmod(0o600), file.Close())
}

func (s *Store) initialize(ctx context.Context) error {
	// Full auto-vacuum reclaims free pages on commit and must be enabled before creating tables.
	if _, err := s.db.ExecContext(ctx, "PRAGMA auto_vacuum = FULL"); err != nil {
		return err
	}
	var vacuumMode int
	if err := s.db.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&vacuumMode); err != nil {
		return err
	}
	if vacuumMode != 1 {
		return errVacuumMode
	}
	var pageSize int64
	if err := s.db.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
		return err
	}
	s.maxPages = s.maxBytes / pageSize

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS snapshots (
			seq INTEGER PRIMARY KEY AUTOINCREMENT,
			at_ns INTEGER NOT NULL,
			data BLOB NOT NULL
		);
		CREATE INDEX IF NOT EXISTS snapshots_at ON snapshots (at_ns);
	`)
	if err != nil {
		return err
	}
	if err := s.prune(ctx, tx, 0); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Close() error {
	return s.db.Close()
}

// Append saves one snapshot and prunes history in the same transaction.
func (s *Store) Append(ctx context.Context, at time.Time, data json.RawMessage) (int64, error) {
	return s.AppendAfter(ctx, 0, at, data)
}

// AppendAfter also makes the sequence higher than last, which the caller may
// have used while the database was unavailable.
func (s *Store) AppendAfter(ctx context.Context, last int64, at time.Time, data json.RawMessage) (int64, error) {
	if int64(len(data)) >= s.maxBytes {
		return 0, errors.New("snapshot exceeds the history size budget")
	}
	if !json.Valid(data) {
		return 0, errors.New("snapshot is invalid JSON")
	}
	atNS := at.UnixNano()
	if !time.Unix(0, atNS).Equal(at) {
		return 0, errors.New("snapshot timestamp is outside the supported range")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO snapshots (seq, at_ns, data) VALUES (
			max(?, coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'snapshots'), 0)) + 1, ?, ?)
	`, last, atNS, []byte(data))
	if err != nil {
		return 0, err
	}
	seq, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := s.prune(ctx, tx, seq); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return seq, nil
}

func (s *Store) cutoff() int64 {
	return s.now().Add(-retention).UnixNano()
}

func (s *Store) prune(ctx context.Context, tx *sql.Tx, keep int64) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM snapshots WHERE at_ns < ?", s.cutoff()); err != nil {
		return err
	}
	for {
		// The commit truncates free pages, so count only the pages that remain in use.
		var usedPages int64
		err := tx.QueryRowContext(ctx, `
			SELECT page_count - freelist_count FROM pragma_page_count(), pragma_freelist_count()
		`).Scan(&usedPages)
		if err != nil {
			return err
		}
		if usedPages <= s.maxPages {
			return nil
		}

		result, err := tx.ExecContext(ctx, `
			DELETE FROM snapshots WHERE seq IN (
				SELECT seq FROM snapshots WHERE seq <> ? ORDER BY seq LIMIT ?
			)
		`, keep, pruneRows)
		if err != nil {
			return err
		}
		deleted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if deleted == 0 {
			return errors.New("snapshot exceeds the history size budget")
		}
	}
}

// Latest returns the newest retained snapshot or sql.ErrNoRows.
func (s *Store) Latest(ctx context.Context) (Record, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT seq, at_ns, data FROM snapshots WHERE at_ns >= ? ORDER BY seq DESC LIMIT 1
	`, s.cutoff())
	return readRecord(row.Scan)
}

// After returns up to limit retained snapshots in ascending sequence order.
func (s *Store) After(ctx context.Context, after int64, limit int) ([]Record, error) {
	records := []Record{}
	if limit <= 0 {
		return records, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT seq, at_ns, data FROM snapshots WHERE seq > ? AND at_ns >= ? ORDER BY seq LIMIT ?
	`, after, s.cutoff(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		record, err := readRecord(rows.Scan)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return records, nil
}

func readRecord(scan func(...any) error) (Record, error) {
	var record Record
	var atNS int64
	var data []byte
	if err := scan(&record.Seq, &atNS, &data); err != nil {
		return Record{}, err
	}
	record.At = time.Unix(0, atNS).UTC()
	record.Data = data
	return record, nil
}
