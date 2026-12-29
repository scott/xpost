package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Networks a draft or account can target.
const (
	NetworkX        = "x"
	NetworkLinkedIn = "linkedin"
	NetworkBlog     = "blog"
)

// LinkedInSpacingMinutes is the default gap for a new LinkedIn account (12 hours).
const LinkedInSpacingMinutes = 720

// LinkedIn connection statuses stored on the row. "expiring" is also derived
// when 14 days or less remain; the row may still say "connected".
const (
	LIConnected = "connected"
	LIExpiring  = "expiring"
	LIReconnect = "reconnect"
)

// OAuth providers sharing oauth_states.
const (
	ProviderX        = "x"
	ProviderLinkedIn = "linkedin"
)

// ErrBadLISlug and ErrLIAccountExists are AddLinkedInAccount's refusals.
var (
	ErrBadLISlug       = errors.New("A LinkedIn account id is 1 to 30 letters or digits, without the li: prefix.")
	ErrLIAccountExists = errors.New("That LinkedIn account is already in xpost.")
)

var liSlugRE = regexp.MustCompile(`^[a-z0-9]{1,30}$`)

// AccountNetwork is the account's network, or ErrNotFound.
func (s *Store) AccountNetwork(ctx context.Context, handle string) (string, error) {
	var n string
	err := s.DB.QueryRowContext(ctx, `SELECT network FROM accounts WHERE handle = ?`, handle).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return n, err
}

// AddLinkedInAccount adds a personal LinkedIn account (kind x, network
// linkedin, 12 hour spacing). slug may include a leading "li:".
func (s *Store) AddLinkedInAccount(ctx context.Context, slug string) (Account, error) {
	slug = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(slug), "li:")))
	if !liSlugRE.MatchString(slug) {
		return Account{}, ErrBadLISlug
	}
	handle := "li:" + slug
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Account{}, err
	}
	defer tx.Rollback()
	var n, pos int
	tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE lower(handle) = lower(?)`, handle).Scan(&n)
	if n > 0 {
		return Account{}, ErrLIAccountExists
	}
	tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), 0) FROM accounts`).Scan(&pos)
	a := Account{
		Handle: handle, Initials: linkedInInitials(slug), Color: "li",
		Network: NetworkLinkedIn, MinSpacingMinutes: LinkedInSpacingMinutes,
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO accounts(handle, initials, color, position, kind, network, min_spacing_minutes, default_clock) VALUES (?, ?, ?, ?, 'x', ?, ?, ?)`,
		a.Handle, a.Initials, a.Color, pos+1, NetworkLinkedIn, LinkedInSpacingMinutes, DefaultLIClock); err != nil {
		return Account{}, err
	}
	return a, tx.Commit()
}

func linkedInInitials(slug string) string {
	if len(slug) >= 2 {
		return strings.ToUpper(slug[:2])
	}
	return strings.ToUpper(slug)
}

func (s *Store) linkedInAccount(ctx context.Context, handle string) bool {
	var n int
	s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE handle = ? AND kind = 'x' AND network = ?`, handle, NetworkLinkedIn).Scan(&n)
	return n == 1
}

// LIAccounts lists personal LinkedIn accounts in display order.
func (s *Store) LIAccounts(ctx context.Context) ([]Account, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT handle, initials, color, paused, network, min_spacing_minutes FROM accounts WHERE network = ? ORDER BY position`, NetworkLinkedIn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		var a Account
		var p int
		if err := rows.Scan(&a.Handle, &a.Initials, &a.Color, &p, &a.Network, &a.MinSpacingMinutes); err != nil {
			return nil, err
		}
		a.Paused = p == 1
		out = append(out, a)
	}
	return out, rows.Err()
}

// LIConn is an account's LinkedIn connection, without tokens.
type LIConn struct {
	Account          string
	PersonURN        string
	Name             string
	PictureURL       string
	Status           string
	LastError        string
	Scope            string
	ExpiresAt        time.Time
	RefreshExpiresAt *time.Time
	ConnectedAt      time.Time
	Generation       int64
}

// LITokens is a decrypted token pair. Never log or render it.
type LITokens struct {
	Access        string
	Refresh       string
	Expiry        time.Time
	RefreshExpiry time.Time
	Scope         string
}

func liAAD(account, field string) []byte {
	return []byte("li_connections:" + account + ":" + field)
}

func liTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func parseLITime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, s)
}

// SaveLIConnection stores or replaces an account's LinkedIn connection.
func (s *Store) SaveLIConnection(ctx context.Context, account string, c LIConn, t LITokens) error {
	if !s.linkedInAccount(ctx, account) {
		return ErrNotFound
	}
	if t.Access == "" || c.PersonURN == "" || c.Name == "" {
		return badInput("incomplete LinkedIn connection")
	}
	access, err := s.Key.Seal([]byte(t.Access), liAAD(account, "access"))
	if err != nil {
		return err
	}
	var refresh []byte
	if t.Refresh != "" {
		refresh, err = s.Key.Seal([]byte(t.Refresh), liAAD(account, "refresh"))
		if err != nil {
			return err
		}
	}
	exp := t.Expiry
	if exp.IsZero() {
		exp = c.ExpiresAt
	}
	scope := t.Scope
	if scope == "" {
		scope = c.Scope
	}
	var refreshExp any
	if !t.RefreshExpiry.IsZero() {
		refreshExp = liTime(t.RefreshExpiry)
	}
	now := liTime(time.Unix(s.now(), 0).UTC())
	_, err = s.DB.ExecContext(ctx, `INSERT INTO li_connections(account, person_urn, name, picture_url, access_enc, refresh_enc, expires_at, refresh_expires_at, scope, status, last_error, connected_at, generation)
		VALUES (?,?,?,?,?,?,?,?,?,?, '', ?, 1)
		ON CONFLICT(account) DO UPDATE SET person_urn=excluded.person_urn, name=excluded.name, picture_url=excluded.picture_url,
			access_enc=excluded.access_enc, refresh_enc=excluded.refresh_enc, expires_at=excluded.expires_at, refresh_expires_at=excluded.refresh_expires_at,
			scope=excluded.scope, status=excluded.status, last_error='', connected_at=excluded.connected_at, generation=li_connections.generation+1`,
		account, c.PersonURN, c.Name, c.PictureURL, access, refresh, liTime(exp), refreshExp, scope, LIConnected, now)
	return err
}

const liConnCols = `account, person_urn, name, picture_url, status, last_error, scope, expires_at, refresh_expires_at, connected_at, generation`

func scanLIConn(r scanner) (*LIConn, error) {
	var c LIConn
	var exp, conn string
	var refresh sql.NullString
	if err := r.Scan(&c.Account, &c.PersonURN, &c.Name, &c.PictureURL, &c.Status, &c.LastError, &c.Scope, &exp, &refresh, &conn, &c.Generation); err != nil {
		return nil, err
	}
	var err error
	if c.ExpiresAt, err = parseLITime(exp); err != nil {
		return nil, err
	}
	if c.ConnectedAt, err = parseLITime(conn); err != nil {
		return nil, err
	}
	if refresh.Valid && refresh.String != "" {
		t, err := parseLITime(refresh.String)
		if err != nil {
			return nil, err
		}
		c.RefreshExpiresAt = &t
	}
	return &c, nil
}

// LIConnection returns an account's connection (no tokens), or ErrNotFound.
func (s *Store) LIConnection(ctx context.Context, account string) (*LIConn, error) {
	c, err := scanLIConn(s.DB.QueryRowContext(ctx, `SELECT `+liConnCols+` FROM li_connections WHERE account = ?`, account))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// LIConnections returns every LinkedIn connection keyed by account.
func (s *Store) LIConnections(ctx context.Context) (map[string]*LIConn, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+liConnCols+` FROM li_connections`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*LIConn{}
	for rows.Next() {
		c, err := scanLIConn(rows)
		if err != nil {
			return nil, err
		}
		out[c.Account] = c
	}
	return out, rows.Err()
}

// LITokensFor decrypts an account's tokens.
func (s *Store) LITokensFor(ctx context.Context, account string) (*LITokens, error) {
	var access, refresh []byte
	var exp, scope string
	var refreshExp sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT access_enc, refresh_enc, expires_at, refresh_expires_at, scope FROM li_connections WHERE account = ?`, account).
		Scan(&access, &refresh, &exp, &refreshExp, &scope)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	plain, err := s.Key.Open(access, liAAD(account, "access"))
	if err != nil {
		return nil, fmt.Errorf("linkedin tokens for %s: cannot decrypt (wrong key?)", account)
	}
	t := &LITokens{Access: string(plain), Scope: scope}
	if t.Expiry, err = parseLITime(exp); err != nil {
		return nil, err
	}
	if len(refresh) > 0 {
		pr, err := s.Key.Open(refresh, liAAD(account, "refresh"))
		if err != nil {
			return nil, fmt.Errorf("linkedin tokens for %s: cannot decrypt (wrong key?)", account)
		}
		t.Refresh = string(pr)
	}
	if refreshExp.Valid {
		if t.RefreshExpiry, err = parseLITime(refreshExp.String); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// UpdateLITokens replaces tokens after a refresh, only at generation gen.
func (s *Store) UpdateLITokens(ctx context.Context, account string, gen int64, t LITokens) (bool, error) {
	access, err := s.Key.Seal([]byte(t.Access), liAAD(account, "access"))
	if err != nil {
		return false, err
	}
	q := `UPDATE li_connections SET access_enc = ?, expires_at = ?, scope = CASE WHEN ? = '' THEN scope ELSE ? END, status = ?, last_error = '', generation = generation + 1`
	args := []any{access, liTime(t.Expiry), t.Scope, t.Scope, LIConnected}
	if t.Refresh != "" {
		refresh, err := s.Key.Seal([]byte(t.Refresh), liAAD(account, "refresh"))
		if err != nil {
			return false, err
		}
		q += `, refresh_enc = ?`
		args = append(args, refresh)
	}
	if !t.RefreshExpiry.IsZero() {
		q += `, refresh_expires_at = ?`
		args = append(args, liTime(t.RefreshExpiry))
	}
	q += ` WHERE account = ? AND generation = ?`
	args = append(args, account, gen)
	res, err := s.DB.ExecContext(ctx, q, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// MarkLIReconnect flags the connection, only if it is still at generation gen.
func (s *Store) MarkLIReconnect(ctx context.Context, account string, gen int64, reason string) (bool, error) {
	if len(reason) > 200 {
		reason = reason[:200]
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE li_connections SET status = ?, last_error = ?, generation = generation + 1 WHERE account = ? AND generation = ?`,
		LIReconnect, reason, account, gen)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// DeleteLIConnection removes the connection and its tokens.
func (s *Store) DeleteLIConnection(ctx context.Context, account string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM li_connections WHERE account = ?`, account)
	return err
}

// UnprocessableError is a validation failure the API reports as HTTP 422.
type UnprocessableError struct{ Msg string }

func (e *UnprocessableError) Error() string { return e.Msg }

func unprocessable(msg string) error { return &UnprocessableError{Msg: msg} }

// RejectPDFThumb refuses a PDF (or a missing row) as an article thumbnail.
func (s *Store) RejectPDFThumb(ctx context.Context, mediaID int64) error {
	var mime string
	err := s.DB.QueryRowContext(ctx, `SELECT mime FROM media WHERE id = ?`, mediaID).Scan(&mime)
	if err != nil {
		return badInput("unknown thumbnail")
	}
	if mime == MimePDF {
		return unprocessable("a PDF cannot be an article thumbnail")
	}
	return nil
}
