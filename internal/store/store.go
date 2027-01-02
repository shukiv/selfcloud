// SPDX-License-Identifier: AGPL-3.0-or-later

// Package store keeps Selfcloud's metadata: accounts, users, folders, the file tree, uploads,
// tokens and the audit log. File contents live on disk, managed elsewhere.
//
// SQL is written with ? placeholders and standard syntax so that a PostgreSQL back end can
// reuse it after a mechanical rebind.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/shukiv/selfcloud/internal/fsutil"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Store is the metadata database.
type Store struct {
	purgeBudget    time.Duration       // zero selects defaultPurgeWriteBudget
	purgeWriteDone func(time.Duration) // test hook, after commit
	// w has a single connection, so writers queue in Go rather than fail with SQLITE_BUSY.
	// Its transactions start with BEGIN IMMEDIATE, taking the write lock up front instead of
	// failing when a read turns into a write.
	w *sql.DB
	// r is a pool of read-only connections; WAL mode lets them read while w writes.
	r   *sql.DB
	log *slog.Logger
	// clock is the time locks read; nil means Now. See SetClock.
	clock func() time.Time
	// webhookOwners judges an endpoint's owners inside every webhook claim (SetWebhookOwnerCheck).
	webhookOwners             WebhookOwnerCheck
	webhookFolderThreshold    int
	webhookDeliveryLimit      int
	webhookNodeCap            int
	webhookPendingLimit       int
	notifyActorPendingLimit   int
	notifyAccountPendingLimit int
	notifyPendingLimit        int
	// writeMu guards writeSubs, the watchers a committed write signals (node_changes.go).
	writeMu   sync.Mutex
	writeSubs map[chan struct{}]struct{}
}

// Options configure Open.
type Options struct {
	Path           string // SQLite file
	AllowNetworkFS bool
	Logger         *slog.Logger
	// WebhookFolderThreshold and WebhookDeliveryLimit are per-store limits. Zero selects the production defaults.
	WebhookFolderThreshold int
	WebhookDeliveryLimit   int
}

// Open opens (creating if needed) the database at opts.Path and applies pending migrations.
// It refuses a database directory on a network or FUSE file system unless AllowNetworkFS is
// set, because SQLite needs POSIX locks and fsync that those do not reliably provide.
func Open(ctx context.Context, opts Options) (*Store, error) {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	dir := filepath.Dir(opts.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	info, err := fsutil.Type(dir)
	if err != nil {
		return nil, fmt.Errorf("store: checking file system of %s: %w", dir, err)
	}
	if info.Network {
		if !opts.AllowNetworkFS {
			return nil, fmt.Errorf("store: %s is on a %s file system; the database needs a local disk "+
				"(set store.allow_network_fs to override at your own risk)", dir, info.Name)
		}
		log.Warn("database is on a network file system", "dir", dir, "fs", info.Name)
	}
	// Create the file owner-only before SQLite does; SQLite gives its -wal and -shm files the
	// database file's permissions.
	f, err := os.OpenFile(opts.Path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	f.Close()

	// synchronous=NORMAL in WAL mode never corrupts the database; after a power cut the last
	// transactions may roll back. Callers that pair a database row with file data write and
	// sync the data first, so a rolled-back row only ever points at data that is really there.
	// journal_size_limit (16 MiB) keeps the write-ahead log from staying large after a checkpoint; the sweep truncates it.
	common := []string{"busy_timeout(10000)", "foreign_keys(1)", "synchronous(NORMAL)", "secure_delete(1)", "journal_size_limit(16777216)"}
	w, err := sql.Open("sqlite", dsn(opts.Path, append(common, "journal_mode(WAL)"), "immediate"))
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	w.SetConnMaxLifetime(0)

	folderThreshold := opts.WebhookFolderThreshold
	if folderThreshold == 0 {
		folderThreshold = WebhookFolderThreshold
	}
	deliveryLimit := opts.WebhookDeliveryLimit
	if deliveryLimit == 0 {
		deliveryLimit = WebhookDeliveryLimit
	}
	s := &Store{w: w, log: log, webhookFolderThreshold: folderThreshold, webhookDeliveryLimit: deliveryLimit,
		webhookNodeCap: WebhookNodeCap, webhookPendingLimit: WebhookPendingLimit,
		notifyActorPendingLimit: NotifyActorPendingLimit, notifyAccountPendingLimit: NotifyAccountPendingLimit,
		notifyPendingLimit: NotifyPendingLimit}
	if err := s.migrate(ctx); err != nil {
		w.Close()
		return nil, err
	}

	r, err := sql.Open("sqlite", dsn(opts.Path, append(common, "query_only(1)"), ""))
	if err != nil {
		w.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	n := max(4, runtime.GOMAXPROCS(0))
	r.SetMaxOpenConns(n)
	r.SetMaxIdleConns(n)
	s.r = r
	if err := s.ensurePersonalFolders(ctx); err != nil {
		s.Close()
		return nil, fmt.Errorf("store: personal folders: %w", err)
	}
	// An upgrade leaves every folder on the search backlog (migration 0032); the job that indexes it is queued here.
	if err := s.ensureSearchJob(ctx); err != nil {
		s.Close()
		return nil, fmt.Errorf("store: search index: %w", err)
	}
	// The full-text tables keep a deleted word in their old segments unless told otherwise: FTS5 then leaves the bytes in
	// the file and in a VACUUM INTO copy. The option is stored in the table, so setting it again is a no-op.
	if err := s.secureDeleteFTS(ctx); err != nil {
		s.Close()
		return nil, fmt.Errorf("store: full-text secure delete: %w", err)
	}
	if err := s.Ping(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func dsn(path string, pragmas []string, txlock string) string {
	q := url.Values{}
	for _, p := range pragmas {
		q.Add("_pragma", p)
	}
	if txlock != "" {
		q.Set("_txlock", txlock)
	}
	return "file:" + path + "?" + q.Encode()
}

// Checkpoint moves the write-ahead log into the database file and truncates the log, so a page freed by a delete, and
// the text it held, leave the -wal file too (decision 46). It reports busy when a reader held the log: that is
// not an error, and the next pass tries again.
func (s *Store) Checkpoint(ctx context.Context) (busy bool, err error) {
	var b, logged, moved int64
	if err := s.w.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&b, &logged, &moved); err != nil {
		return false, err
	}
	return b != 0, nil
}

// Close closes the database.
func (s *Store) Close() error {
	var errs []error
	if s.r != nil {
		errs = append(errs, s.r.Close())
	}
	errs = append(errs, s.w.Close())
	return errors.Join(errs...)
}

// Ping checks that both connection pools answer.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.w.PingContext(ctx); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if err := s.r.PingContext(ctx); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	return nil
}

// write runs fn in a write transaction, committing if fn returns nil. The watchers are signalled only when the
// commit wrote journal rows: the journal's counter before and after fn tells whether it grew, so a write that
// touches no node does not wake a changes long poll.
func (s *Store) write(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit
	headBefore, err := JournalCounterIn(ctx, tx)
	if err != nil {
		return fmt.Errorf("store: journal head: %w", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	headAfter, err := JournalCounterIn(ctx, tx)
	if err != nil {
		return fmt.Errorf("store: journal head: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit: %w", err)
	}
	if headAfter > headBefore {
		s.notifyWrites()
	}
	return nil
}

// now returns the current time as stored: Unix milliseconds.
func now() int64 { return time.Now().UnixMilli() }

type migration struct {
	version int
	name    string
	sql     string
	// foreignKeysOff runs the migration with foreign keys off, which a table rebuild needs: with them on,
	// DROP TABLE on a parent deletes the children through their cascades. See applyMigration.
	foreignKeysOff bool
}

// foreignKeysOffDirective is the line a migration carries to ask for foreign keys off.
const foreignKeysOffDirective = "-- runner: foreign_keys=off"

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		num, _, ok := strings.Cut(e.Name(), "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil || v <= 0 {
			return nil, fmt.Errorf("store: migration %q is not named NNNN_name.sql", e.Name())
		}
		b, err := migrationFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: e.Name(), sql: string(b), foreignKeysOff: hasDirective(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i := range out {
		if out[i].version != i+1 {
			return nil, fmt.Errorf("store: migrations are not numbered 1, 2, 3...: found %s", out[i].name)
		}
	}
	return out, nil
}

// SchemaVersion returns the highest migration applied.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var v sql.NullInt64
	err := s.w.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&v)
	return int(v.Int64), err
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.w.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		name       TEXT    NOT NULL,
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	migrations, err := loadMigrations()
	if err != nil {
		return err
	}
	current, err := s.SchemaVersion(ctx)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if current > len(migrations) {
		return fmt.Errorf("store: database schema version %d is newer than this binary knows (%d); "+
			"run a newer selfcloud", current, len(migrations))
	}
	if err := s.checkAppliedNames(ctx, migrations); err != nil {
		return err
	}
	return s.applyMigrations(ctx, migrations[current:])
}

// checkAppliedNames refuses to start when a version the database has applied has a different file name in this binary.
// Migrations are matched by number, so two builds that each took the same number would otherwise have the second one
// skipped on a database that ran the first, and nothing would say so. The check reads the record of each applied version
// before anything is applied. migrations is numbered from 1 with no gaps (loadMigrations), so the version indexes it.
func (s *Store) checkAppliedNames(ctx context.Context, migrations []migration) error {
	rows, err := s.w.QueryContext(ctx, "SELECT version, name FROM schema_migrations ORDER BY version")
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var version int
		var recorded string
		if err := rows.Scan(&version, &recorded); err != nil {
			return fmt.Errorf("store: %w", err)
		}
		if version < 1 || version > len(migrations) {
			continue // a version this binary does not know is refused by migrate
		}
		if m := migrations[version-1]; m.name != recorded {
			return fmt.Errorf("store: migration %d ran as %s, but this binary has %s for that number; "+
				"two builds took the same number: refusing to start", version, recorded, m.name)
		}
	}
	return rows.Err()
}

// hasDirective reports whether a migration asks the runner for foreign keys off. Only the first line counts: the
// same text later in the file is a comment.
func hasDirective(b []byte) bool {
	first, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(first) == foreignKeysOffDirective
}

// applyMigrations runs migs in order, each in its own transaction.
func (s *Store) applyMigrations(ctx context.Context, migs []migration) error {
	for _, m := range migs {
		if err := s.applyMigration(ctx, m); err != nil {
			return fmt.Errorf("store: migration %s: %w", m.name, err)
		}
		s.log.Info("applied migration", "name", m.name)
	}
	return nil
}

// applyMigration runs one migration and records it, in one transaction. A migration with foreignKeysOff
// runs with foreign keys off, which PRAGMA cannot change inside a transaction, so it is switched off on the
// writer connection first. Before the commit, PRAGMA foreign_key_check must find no row: a rebuild that left
// a dangling reference is rolled back. Foreign keys go back on whatever happened.
func (s *Store) applyMigration(ctx context.Context, m migration) (err error) {
	if m.foreignKeysOff {
		if _, err := s.w.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
			return err
		}
		defer func() {
			// The rebuild has committed or rolled back by now, so it is safe to turn the checks back on.
			if _, ferr := s.w.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys = ON"); ferr != nil && err == nil {
				err = ferr
			}
		}()
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if m.foreignKeysOff {
			if err := requireForeignKeysOff(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			return err
		}
		if m.foreignKeysOff {
			if err := foreignKeyCheck(ctx, tx); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
			m.version, m.name, now())
		return err
	})
}

// requireForeignKeysOff refuses a migration transaction that starts with foreign keys on. PRAGMA foreign_keys
// does nothing inside a transaction, so the runner switches it off before BEGIN; if that did not take, a
// DROP TABLE would cascade into the child tables, and the check after the rebuild could not see the rows lost.
func requireForeignKeysOff(ctx context.Context, tx *sql.Tx) error {
	var on int
	if err := tx.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&on); err != nil {
		return err
	}
	if on != 0 {
		return fmt.Errorf("foreign keys are on inside the migration's transaction; a rebuild would cascade into other tables")
	}
	return nil
}

// foreignKeyCheck fails when PRAGMA foreign_key_check reports any row inside tx. The error names the tables with
// violations, so an operator knows where to look; it covers the whole database, so a database that already holds
// dangling references cannot be upgraded until they are repaired.
func foreignKeyCheck(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	tables := map[string]int{}
	n := 0
	for rows.Next() {
		var table, parent string
		var rowid sql.NullInt64
		var fkid int
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return err
		}
		tables[table]++
		n++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if n > 0 {
		names := make([]string, 0, len(tables))
		for t := range tables {
			names = append(names, fmt.Sprintf("%s (%d)", t, tables[t]))
		}
		sort.Strings(names)
		return fmt.Errorf("%d foreign key violations after the rebuild in %s; the migration is rolled back",
			n, strings.Join(names, ", "))
	}
	return nil
}
