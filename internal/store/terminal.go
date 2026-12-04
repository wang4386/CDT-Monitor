package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/security"
)

// Terminal extension storage (Plan 05). Two design rules drive this file:
//
//   - SSH secrets are encrypted with a DEDICATED key file (terminal.key)
//     that backup packaging never includes, so an exported backup holding
//     data.sqlite cannot decrypt them (Plan 05 §11-1).
//   - Host trust (SSH host key fingerprints) lives in its own table,
//     independent of login profiles, so "remember this host" works without
//     saving any credential (Plan 05 §11-6).

const terminalKeyFile = "terminal.key"

// terminalCipher loads (creating on first use) the dedicated terminal key.
// Loading is lazy so installs that never enable the terminal extension
// never create the file, and a damaged terminal.key cannot break startup.
func (s *Store) terminalCipherLoad() (*security.Cipher, error) {
	s.termCipherOnce.Do(func() {
		s.termCipher, s.termCipherErr = security.LoadOrCreateCipherNamed(s.dataDir, terminalKeyFile)
	})
	return s.termCipher, s.termCipherErr
}

func (s *Store) encryptTerminal(plaintext string) (string, error) {
	c, err := s.terminalCipherLoad()
	if err != nil {
		return "", err
	}
	return c.Encrypt(plaintext)
}

func (s *Store) decryptTerminal(value string) (string, error) {
	c, err := s.terminalCipherLoad()
	if err != nil {
		return "", err
	}
	return c.Decrypt(value)
}

// TerminalProfile is the non-secret view of a saved SSH connection profile.
// The secret itself never leaves the store through this type.
type TerminalProfile struct {
	AccountID        int64  `json:"account_id"`
	Host             string `json:"host"`
	Port             int    `json:"port"`
	Username         string `json:"username"`
	AuthType         string `json:"auth_type"` // "password" | "key"
	SecretConfigured bool   `json:"secret_configured"`
	UpdatedAt        int64  `json:"updated_at"`
}

// TerminalSecret is the decrypted credential payload of a profile. It is
// only ever produced for the SSH dial path, never serialized to clients.
type TerminalSecret struct {
	Password   string `json:"password,omitempty"`
	PrivateKey string `json:"private_key,omitempty"`
	Passphrase string `json:"passphrase,omitempty"`
}

func scanTerminalProfile(row interface {
	Scan(dest ...any) error
}) (*TerminalProfile, error) {
	var p TerminalProfile
	var secret string
	if err := row.Scan(&p.AccountID, &p.Host, &p.Port, &p.Username, &p.AuthType, &secret, &p.UpdatedAt); err != nil {
		return nil, err
	}
	p.SecretConfigured = strings.TrimSpace(secret) != ""
	return &p, nil
}

const terminalProfileColumns = `account_id, host, port, username, auth_type, secret, updated_at`

func (s *Store) GetTerminalProfile(ctx context.Context, accountID int64) (*TerminalProfile, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+terminalProfileColumns+` FROM terminal_profiles WHERE account_id=?`, accountID)
	p, err := scanTerminalProfile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (s *Store) ListTerminalProfiles(ctx context.Context) ([]TerminalProfile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+terminalProfileColumns+` FROM terminal_profiles ORDER BY account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TerminalProfile{}
	for rows.Next() {
		p, err := scanTerminalProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// SaveTerminalProfile upserts a profile. A nil secret keeps the stored
// secret blob untouched (blank=keep, same convention as config secrets);
// a non-nil secret replaces it wholesale.
func (s *Store) SaveTerminalProfile(ctx context.Context, p TerminalProfile, secret *TerminalSecret) error {
	if p.Port <= 0 || p.Port > 65535 {
		return errors.New("terminal port out of range")
	}
	if p.AuthType != "key" {
		p.AuthType = "password"
	}
	var existing string
	err := s.db.QueryRowContext(ctx, `SELECT secret FROM terminal_profiles WHERE account_id=?`, p.AccountID).Scan(&existing)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	blob := existing
	if secret != nil {
		raw, err := json.Marshal(secret)
		if err != nil {
			return err
		}
		blob, err = s.encryptTerminal(string(raw))
		if err != nil {
			return fmt.Errorf("encrypt terminal secret: %w", err)
		}
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO terminal_profiles(account_id, host, port, username, auth_type, secret, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET host=excluded.host, port=excluded.port,
			username=excluded.username, auth_type=excluded.auth_type,
			secret=excluded.secret, updated_at=excluded.updated_at`,
		p.AccountID, strings.TrimSpace(p.Host), p.Port, strings.TrimSpace(p.Username),
		p.AuthType, blob, time.Now().Unix())
	return err
}

// GetTerminalSecret decrypts the stored credential for the dial path, but
// only when the stored profile still describes exactly the requested
// target (host, port, username, auth type). The tuple check and the
// secret read happen in a single query, so a profile saved concurrently
// for a different target can never be combined with this request's
// endpoint (Plan 05 §11-5, hardened after Codex review). It returns
// (nil, nil) when no secret is stored or the tuple does not match.
func (s *Store) GetTerminalSecret(ctx context.Context, accountID int64, host string, port int, username, authType string) (*TerminalSecret, error) {
	var gotHost, gotUser, gotAuth, blob string
	var gotPort int
	err := s.db.QueryRowContext(ctx, `SELECT host, port, username, auth_type, secret FROM terminal_profiles WHERE account_id=?`, accountID).
		Scan(&gotHost, &gotPort, &gotUser, &gotAuth, &blob)
	if errors.Is(err, sql.ErrNoRows) || strings.TrimSpace(blob) == "" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if gotHost != strings.TrimSpace(host) || gotPort != port ||
		gotUser != strings.TrimSpace(username) || gotAuth != authType {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	raw, err := s.decryptTerminal(blob)
	if err != nil {
		return nil, fmt.Errorf("decrypt terminal secret: %w", err)
	}
	var secret TerminalSecret
	if err := json.Unmarshal([]byte(raw), &secret); err != nil {
		return nil, fmt.Errorf("decode terminal secret: %w", err)
	}
	return &secret, nil
}

// DeleteTerminalProfile removes the saved credentials AND the host trust
// rows of an account: deleting a saved connection resets the instance to
// first-connect state (Plan 05 §5.4).
func (s *Store) DeleteTerminalProfile(ctx context.Context, accountID int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		return purgeTerminalDataTx(ctx, tx, accountID)
	})
}

// --- Host trust -----------------------------------------------------------

// GetTerminalTrust returns the stored fingerprint and host key for an
// endpoint, or ok=false when this endpoint was never confirmed.
func (s *Store) GetTerminalTrust(ctx context.Context, accountID int64, host string, port int) (fingerprint, hostKey string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT fingerprint, host_key FROM terminal_host_trust WHERE account_id=? AND host=? AND port=?`,
		accountID, strings.TrimSpace(host), port).Scan(&fingerprint, &hostKey)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return fingerprint, hostKey, true, nil
}

// SaveTerminalTrustIfAbsent records a freshly confirmed host key only when
// no trust row exists yet for the endpoint (compare-and-swap semantics for
// concurrent first connects). It reports whether the row was written; when
// it returns false the caller must re-read and compare instead of trusting.
func (s *Store) SaveTerminalTrustIfAbsent(ctx context.Context, accountID int64, host string, port int, fingerprint, hostKey string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO terminal_host_trust(account_id, host, port, fingerprint, host_key, updated_at)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, host, port) DO NOTHING`,
		accountID, strings.TrimSpace(host), port, fingerprint, hostKey, time.Now().Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeleteTerminalTrust drops every trust row of an account (fingerprint
// reset from the edit-connection flow).
func (s *Store) DeleteTerminalTrust(ctx context.Context, accountID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM terminal_host_trust WHERE account_id=?`, accountID)
	return err
}

// DeleteTerminalTrustEndpoint drops the trust row of one endpoint only,
// so resetting a reinstalled host does not untrust the account's other
// endpoints.
func (s *Store) DeleteTerminalTrustEndpoint(ctx context.Context, accountID int64, host string, port int) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM terminal_host_trust WHERE account_id=? AND host=? AND port=?`,
		accountID, strings.TrimSpace(host), port)
	return err
}

// TerminalTrustEntry is one confirmed host endpoint of an account.
type TerminalTrustEntry struct {
	AccountID   int64
	Host        string
	Port        int
	Fingerprint string
}

// ListTerminalTrust returns every trust row, so the settings UI can offer
// a fingerprint reset even for endpoints that have trust but no saved
// profile (trust can be recorded without saving credentials).
func (s *Store) ListTerminalTrust(ctx context.Context) ([]TerminalTrustEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT account_id, host, port, fingerprint FROM terminal_host_trust ORDER BY account_id, host, port`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TerminalTrustEntry
	for rows.Next() {
		var e TerminalTrustEntry
		if err := rows.Scan(&e.AccountID, &e.Host, &e.Port, &e.Fingerprint); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// --- Audit ----------------------------------------------------------------

// TerminalAuditEntry is one terminal session's metadata. Commands and
// output are never recorded (Plan 05 detail 8).
type TerminalAuditEntry struct {
	ID          int64
	AccountID   int64
	SessionHash string
	Host        string
	Port        int
	Username    string
	ClientIP    string
	StartedAt   int64
	EndedAt     int64
	EndReason   string
}

func (s *Store) StartTerminalAudit(ctx context.Context, e TerminalAuditEntry) (int64, error) {
	if e.StartedAt == 0 {
		e.StartedAt = time.Now().Unix()
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO terminal_audit(account_id, session_hash, host, port, username, client_ip, started_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)`,
		e.AccountID, e.SessionHash, e.Host, e.Port, e.Username, e.ClientIP, e.StartedAt)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// FinishTerminalAudit settles an audit row exactly once; a row left with
// ended_at=0 means the process died mid-session.
func (s *Store) FinishTerminalAudit(ctx context.Context, id int64, reason string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE terminal_audit SET ended_at=?, end_reason=? WHERE id=? AND ended_at=0`,
		time.Now().Unix(), reason, id)
	return err
}

// LatestTerminalAudit returns the most recent audit row of an account, or
// (nil, nil) when the account has no recorded sessions.
func (s *Store) LatestTerminalAudit(ctx context.Context, accountID int64) (*TerminalAuditEntry, error) {
	var e TerminalAuditEntry
	err := s.db.QueryRowContext(ctx, `
		SELECT id, account_id, session_hash, host, port, username, client_ip, started_at, ended_at, end_reason
		FROM terminal_audit WHERE account_id=? ORDER BY id DESC LIMIT 1`, accountID).
		Scan(&e.ID, &e.AccountID, &e.SessionHash, &e.Host, &e.Port, &e.Username, &e.ClientIP, &e.StartedAt, &e.EndedAt, &e.EndReason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// --- Purge hooks ------------------------------------------------------------

func purgeTerminalDataTx(ctx context.Context, tx *sql.Tx, accountID int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM terminal_profiles WHERE account_id=?`, accountID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM terminal_host_trust WHERE account_id=?`, accountID)
	return err
}

func (s *Store) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
