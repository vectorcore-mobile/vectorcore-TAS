// Package store keeps each user's supplementary service settings: one simservs
// document (TS 24.623 V17.2.0 §6.2) per user, in SQLite (operator decision
// 2026-12-11, docs/plans/m2.md §5).
//
// TS 24.623 §5.3.2: "The XCAP server can store data related to the
// configuration of supplementary services"; §5.2.3.1: "An Application Server
// implements the role of an XCAP server".
//
// ref: vectorcore-xcap-Asterisk internal/store/sqlite.go (the same driver,
// modernc.org/sqlite: pure Go, no cgo).
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// Errors.
var (
	ErrNotFound = errors.New("store: no document for this user")
	// ErrPrecondition: the entity tag given does not match the stored one
	// (RFC 4825 §7.11 uses If-Match for conditional changes).
	ErrPrecondition = errors.New("store: entity tag does not match")
)

// Doc is one user's document.
type Doc struct {
	User    string // the key (see Key)
	XML     []byte
	ETag    string
	Updated time.Time
}

// Store is the database.
type Store struct {
	db *sql.DB
}

// Open opens or creates the database file, and its directory.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("store: no path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	// One connection: SQLite allows one writer, and the TAS's load is small.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS simservs (
  user    TEXT PRIMARY KEY,
  doc     BLOB NOT NULL,
  etag    TEXT NOT NULL,
  updated TEXT NOT NULL
)`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Get returns a user's document; key is a value from Key.
func (s *Store) Get(ctx context.Context, key string) (Doc, error) {
	d := Doc{User: key}
	var updated string
	err := s.db.QueryRowContext(ctx, `SELECT doc, etag, updated FROM simservs WHERE user = ?`, key).
		Scan(&d.XML, &d.ETag, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Doc{}, ErrNotFound
	}
	if err != nil {
		return Doc{}, fmt.Errorf("store: %w", err)
	}
	d.Updated, _ = time.Parse(time.RFC3339Nano, updated)
	return d, nil
}

// Put stores a user's document and returns its new entity tag. With ifMatch
// not "", the document is changed only if its entity tag is that one ("*":
// only if one exists).
func (s *Store) Put(ctx context.Context, key string, doc []byte, ifMatch string) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("store: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := check(ctx, tx, key, ifMatch); err != nil {
		return "", err
	}
	etag := rand.Text()
	if _, err := tx.ExecContext(ctx, `INSERT INTO simservs (user, doc, etag, updated) VALUES (?, ?, ?, ?)
ON CONFLICT(user) DO UPDATE SET doc = excluded.doc, etag = excluded.etag, updated = excluded.updated`,
		key, doc, etag, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return "", fmt.Errorf("store: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("store: %w", err)
	}
	return etag, nil
}

// Delete removes a user's document, with ifMatch as for Put.
func (s *Store) Delete(ctx context.Context, key, ifMatch string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := check(ctx, tx, key, ifMatch); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM simservs WHERE user = ?`, key)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func check(ctx context.Context, tx *sql.Tx, key, ifMatch string) error {
	if ifMatch == "" {
		return nil
	}
	var etag string
	err := tx.QueryRowContext(ctx, `SELECT etag FROM simservs WHERE user = ?`, key).Scan(&etag)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrPrecondition
	case err != nil:
		return fmt.Errorf("store: %w", err)
	case ifMatch != "*" && ifMatch != etag:
		return ErrPrecondition
	}
	return nil
}

// Users lists the users that have a document, in key order.
func (s *Store) Users(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user FROM simservs ORDER BY user`)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// Key returns the key a user's document is stored under, for a public user
// identity (the XCAP User Identity, TS 24.623 §5.2.1; the served user in
// P-Served-User, RFC 5502), or false for a value that is not a SIP, SIPS or
// tel URI.
//
//   - A global telephone number, as a tel URI (RFC 3966) or as a SIP URI whose
//     user part is "+" and digits, gives "tel:+<digits>" (visual separators
//     removed, RFC 3966 §5.1.1).
//   - Any other SIP URI gives "sip:<user>@<host>" (host in lower case, no
//     port, parameters or headers); a local tel URI gives
//     "tel:<number>;phone-context=<context>".
//
// OPEN: TS 23.228 §4.3.3.2 — service data belongs to an alias group of public
// user identities, which the AS learns over Sh; the TAS has no Sh client. Until
// then the SIP and tel forms of one global number are taken as the same user
// (for example the XUI sip:+15550100@ims.example.net the phone uses and the
// tel:+15550100 the S-CSCF may name as served user). Other aliases are not
// known.
func Key(uri string) (string, bool) {
	uri = strings.TrimSpace(uri)
	scheme, rest, ok := strings.Cut(uri, ":")
	if !ok {
		return "", false
	}
	switch strings.ToLower(scheme) {
	case "tel":
		num, params, _ := strings.Cut(rest, ";")
		num = strings.Map(func(r rune) rune {
			if strings.ContainsRune("-.()", r) {
				return -1
			}
			return r
		}, num)
		if num == "" {
			return "", false
		}
		if global(num) {
			return "tel:" + num, true
		}
		for p := range strings.SplitSeq(params, ";") {
			if n, v, _ := strings.Cut(p, "="); strings.EqualFold(n, "phone-context") {
				return "tel:" + num + ";phone-context=" + strings.ToLower(v), true
			}
		}
		return "", false // RFC 3966 §5.1.5: a local number needs a phone-context
	case "sip", "sips":
		user, host, ok := strings.Cut(rest, "@")
		if !ok || user == "" {
			return "", false
		}
		if u, _, _ := strings.Cut(user, ";"); global(u) {
			return "tel:" + u, true
		}
		host, _, _ = strings.Cut(host, ";")
		host, _, _ = strings.Cut(host, "?")
		if h, _, ok := strings.Cut(host, ":"); ok && !strings.HasPrefix(host, "[") {
			host = h
		}
		if host == "" {
			return "", false
		}
		return "sip:" + user + "@" + strings.ToLower(host), true
	}
	return "", false
}

// global: "+" followed by digits only.
func global(s string) bool {
	return len(s) > 1 && s[0] == '+' && strings.Trim(s[1:], "0123456789") == ""
}
