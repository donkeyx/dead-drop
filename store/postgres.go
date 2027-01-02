package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// Postgres is a shared database store suitable for multiple application replicas.
type Postgres struct {
	db *sql.DB
}

// OpenPostgres opens a PostgreSQL database from a connection URL and applies
// any pending migrations (see migrate.go). ctx bounds the connect and migrate.
// This is the local dev and test path; in prod migrations run separately with
// "dead-drop migrate" and the server uses OpenPostgresNoMigrate.
func OpenPostgres(ctx context.Context, databaseURL string) (*Postgres, error) {
	return openPostgres(ctx, databaseURL, true)
}

// OpenPostgresNoMigrate opens a PostgreSQL database without migrating. The
// caller should check SchemaVersion against RequiredSchemaVersion.
func OpenPostgresNoMigrate(ctx context.Context, databaseURL string) (*Postgres, error) {
	return openPostgres(ctx, databaseURL, false)
}

func openPostgres(ctx context.Context, databaseURL string, migrate bool) (*Postgres, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, errors.New("store: empty postgres database URL")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, err
	}
	// Bounded pool so a burst of requests cannot use up the server's
	// connection limit. serve overrides it with DEADDROP_DB_MAX_CONNS.
	db.SetMaxOpenConns(DefaultMaxConns)
	db.SetMaxIdleConns(DefaultMaxConns)
	db.SetConnMaxIdleTime(5 * time.Minute)
	s := &Postgres{db: db}
	if err := s.db.PingContext(ctx); err != nil {
		_ = s.db.Close()
		return nil, err
	}
	if migrate {
		if _, err := migratePostgres(ctx, s.db); err != nil {
			_ = s.db.Close()
			return nil, err
		}
	}
	return s, nil
}

func postgresIncr(ctx context.Context, e execer, name string, n int64) error {
	if n == 0 {
		return nil
	}
	_, err := e.ExecContext(ctx, `
INSERT INTO deaddrop.stats (name, value) VALUES ($1, $2)
ON CONFLICT (name) DO UPDATE SET value = deaddrop.stats.value + EXCLUDED.value`, name, n)
	return err
}

// DefaultMaxConns is the pool size a Postgres store opens with.
const DefaultMaxConns = 10

// SetMaxConns caps open connections (n <= 0 means no cap).
func (s *Postgres) SetMaxConns(n int) {
	s.db.SetMaxOpenConns(n)
	s.db.SetMaxIdleConns(n)
}

func (s *Postgres) Close() error { return s.db.Close() }

func (s *Postgres) Create(ctx context.Context, meta Meta, blob []byte) error {
	if !ValidID(meta.ID) {
		return ErrInvalidID
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `
INSERT INTO deaddrop.secrets (id, blob, created_at, expires_at, burn, size, fmt_version)
VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		meta.ID, blob, meta.CreatedAt.UTC(), meta.ExpiresAt.UTC(), meta.BurnAfterRead,
		int64(len(blob)), meta.FormatVersion)
	if isPostgresUniqueViolation(err) {
		return ErrExists
	}
	if err != nil {
		return err
	}
	if err := postgresIncr(ctx, tx, statCreated, 1); err != nil {
		return err
	}
	if meta.HasPassphrase {
		if err := postgresIncr(ctx, tx, statPassphrase, 1); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Take locks the row inside a transaction so concurrent replicas cannot both
// deliver a burn-after-read record.
func (s *Postgres) Take(ctx context.Context, id string) (Record, error) {
	if !ValidID(id) {
		return Record{}, ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = tx.Rollback() }()

	rec, err := s.scanRecord(ctx, tx, id, true)
	if err != nil {
		return Record{}, err
	}
	if !rec.Meta.ExpiresAt.After(time.Now().UTC()) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM deaddrop.secrets WHERE id = $1`, id); err != nil {
			return Record{}, err
		}
		if err := postgresIncr(ctx, tx, statExpired, 1); err != nil {
			return Record{}, err
		}
		if err := tx.Commit(); err != nil {
			return Record{}, err
		}
		return Record{}, ErrNotFound
	}
	if rec.Meta.BurnAfterRead {
		if _, err := tx.ExecContext(ctx, `DELETE FROM deaddrop.secrets WHERE id = $1`, id); err != nil {
			return Record{}, err
		}
		if err := postgresIncr(ctx, tx, statBurned, 1); err != nil {
			return Record{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Record{}, err
	}
	return rec, nil
}

func (s *Postgres) Get(ctx context.Context, id string) (Record, error) {
	if !ValidID(id) {
		return Record{}, ErrNotFound
	}
	return s.scanRecord(ctx, s.db, id, false)
}

func (s *Postgres) Delete(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM deaddrop.secrets WHERE id = $1`, id)
	return err
}

func (s *Postgres) DeleteExpired(ctx context.Context, now time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `DELETE FROM deaddrop.secrets WHERE expires_at <= $1`, now.UTC())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := postgresIncr(ctx, tx, statExpired, n); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int(n), nil
}

func (s *Postgres) Stats(ctx context.Context) (Counters, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, value FROM deaddrop.stats`)
	if err != nil {
		return Counters{}, err
	}
	defer rows.Close()
	m := map[string]int64{}
	for rows.Next() {
		var name string
		var value int64
		if err := rows.Scan(&name, &value); err != nil {
			return Counters{}, err
		}
		m[name] = value
	}
	return countersFromMap(m), rows.Err()
}

func (s *Postgres) Usage(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(size), 0)::bigint FROM deaddrop.secrets WHERE expires_at > $1`, time.Now().UTC()).Scan(&n)
	return n, err
}

func (s *Postgres) Size(ctx context.Context, id string) (int64, error) {
	if !ValidID(id) {
		return 0, ErrNotFound
	}
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT size FROM deaddrop.secrets WHERE id = $1`, id).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return n, err
}

func (s *Postgres) Count(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM deaddrop.secrets WHERE expires_at > $1`, time.Now().UTC()).Scan(&n)
	return n, err
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (s *Postgres) scanRecord(ctx context.Context, q queryer, id string, forUpdate bool) (Record, error) {
	lock := ""
	if forUpdate {
		lock = " FOR UPDATE"
	}
	var rec Record
	var fmtVersion int16
	err := q.QueryRowContext(ctx, `
SELECT blob, created_at, expires_at, burn, size, fmt_version
FROM deaddrop.secrets WHERE id = $1`+lock, id).Scan(
		&rec.Blob, &rec.Meta.CreatedAt, &rec.Meta.ExpiresAt, &rec.Meta.BurnAfterRead,
		&rec.Meta.Size, &fmtVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	rec.Meta.ID = id
	rec.Meta.FormatVersion = uint8(fmtVersion)
	rec.Meta.Size = int64(len(rec.Blob))
	return rec, nil
}

func isPostgresUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

var _ Store = (*Postgres)(nil)
