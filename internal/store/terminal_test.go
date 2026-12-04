package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func openTerminalTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.db.Close() })
	return st
}

func TestTerminalProfileSecretLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTerminalTestStore(t)

	if p, err := st.GetTerminalProfile(ctx, 7); err != nil || p != nil {
		t.Fatalf("expected no profile, got %v, %v", p, err)
	}

	secret := &TerminalSecret{Password: "s3cret-pw"}
	if err := st.SaveTerminalProfile(ctx, TerminalProfile{AccountID: 7, Host: "1.2.3.4", Port: 22, Username: "root", AuthType: "password"}, secret); err != nil {
		t.Fatalf("save profile: %v", err)
	}
	p, err := st.GetTerminalProfile(ctx, 7)
	if err != nil || p == nil {
		t.Fatalf("get profile: %v %v", p, err)
	}
	if !p.SecretConfigured || p.Host != "1.2.3.4" || p.Username != "root" {
		t.Fatalf("unexpected profile: %+v", p)
	}
	got, err := st.GetTerminalSecret(ctx, 7, "1.2.3.4", 22, "root", "password")
	if err != nil || got == nil || got.Password != "s3cret-pw" {
		t.Fatalf("get secret: %+v %v", got, err)
	}
	// Tuple mismatch: the secret must not be handed out for another
	// target, even though the profile (and its secret) exists.
	if got, err := st.GetTerminalSecret(ctx, 7, "9.9.9.9", 22, "root", "password"); err != nil || got != nil {
		t.Fatalf("secret leaked across targets: %+v %v", got, err)
	}

	// Blank=keep: saving with a nil secret must preserve the stored secret.
	if err := st.SaveTerminalProfile(ctx, TerminalProfile{AccountID: 7, Host: "5.6.7.8", Port: 2222, Username: "admin", AuthType: "password"}, nil); err != nil {
		t.Fatalf("save keep: %v", err)
	}
	got, err = st.GetTerminalSecret(ctx, 7, "5.6.7.8", 2222, "admin", "password")
	if err != nil || got == nil || got.Password != "s3cret-pw" {
		t.Fatalf("secret not kept: %+v %v", got, err)
	}
	// The old tuple no longer matches after the profile moved.
	if got, err := st.GetTerminalSecret(ctx, 7, "1.2.3.4", 22, "root", "password"); err != nil || got != nil {
		t.Fatalf("secret served for stale tuple: %+v %v", got, err)
	}
	p, _ = st.GetTerminalProfile(ctx, 7)
	if p.Host != "5.6.7.8" || p.Port != 2222 {
		t.Fatalf("profile fields not updated: %+v", p)
	}

	// Replace: a non-nil secret replaces wholesale.
	if err := st.SaveTerminalProfile(ctx, TerminalProfile{AccountID: 7, Host: "5.6.7.8", Port: 2222, Username: "admin", AuthType: "key"}, &TerminalSecret{PrivateKey: "KEYDATA", Passphrase: "pp"}); err != nil {
		t.Fatalf("save replace: %v", err)
	}
	got, err = st.GetTerminalSecret(ctx, 7, "5.6.7.8", 2222, "admin", "key")
	if err != nil || got == nil || got.PrivateKey != "KEYDATA" || got.Passphrase != "pp" || got.Password != "" {
		t.Fatalf("secret not replaced: %+v %v", got, err)
	}

	list, err := st.ListTerminalProfiles(ctx)
	if err != nil || len(list) != 1 || list[0].AccountID != 7 {
		t.Fatalf("list: %+v %v", list, err)
	}

	if err := st.DeleteTerminalProfile(ctx, 7); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if p, _ := st.GetTerminalProfile(ctx, 7); p != nil {
		t.Fatalf("profile still present after delete: %+v", p)
	}
}

func TestTerminalSecretUsesDedicatedKey(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.db.Close()

	if err := st.SaveTerminalProfile(ctx, TerminalProfile{AccountID: 1, Host: "h", Port: 22, Username: "root"}, &TerminalSecret{Password: "pw"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	// terminal.key must exist with 0600 and differ from master.key.
	info, err := os.Stat(filepath.Join(dir, "terminal.key"))
	if err != nil {
		t.Fatalf("terminal.key missing: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("terminal.key permissions = %v, want 0600", info.Mode().Perm())
	}
	termKey, _ := os.ReadFile(filepath.Join(dir, "terminal.key"))
	masterKey, _ := os.ReadFile(filepath.Join(dir, "master.key"))
	if string(termKey) == string(masterKey) {
		t.Fatal("terminal.key must differ from master.key")
	}
	// The stored blob must not be decryptable with the master cipher.
	var blob string
	if err := st.db.QueryRowContext(ctx, `SELECT secret FROM terminal_profiles WHERE account_id=1`).Scan(&blob); err != nil {
		t.Fatalf("read blob: %v", err)
	}
	if _, err := st.Decrypt(blob); err == nil {
		t.Fatal("terminal secret decryptable with master key; dedicated key not in effect")
	}
}

func TestTerminalTrustLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTerminalTestStore(t)

	if _, _, ok, err := st.GetTerminalTrust(ctx, 3, "1.2.3.4", 22); err != nil || ok {
		t.Fatalf("expected no trust, ok=%v err=%v", ok, err)
	}
	wrote, err := st.SaveTerminalTrustIfAbsent(ctx, 3, "1.2.3.4", 22, "SHA256:aaa", "key-a")
	if err != nil || !wrote {
		t.Fatalf("first save: wrote=%v err=%v", wrote, err)
	}
	// CAS: a second writer must not overwrite.
	wrote, err = st.SaveTerminalTrustIfAbsent(ctx, 3, "1.2.3.4", 22, "SHA256:bbb", "key-b")
	if err != nil || wrote {
		t.Fatalf("second save should be a no-op: wrote=%v err=%v", wrote, err)
	}
	fp, key, ok, err := st.GetTerminalTrust(ctx, 3, "1.2.3.4", 22)
	if err != nil || !ok || fp != "SHA256:aaa" || key != "key-a" {
		t.Fatalf("trust = %q %q ok=%v err=%v", fp, key, ok, err)
	}
	// A different port is a different endpoint.
	if _, _, ok, _ := st.GetTerminalTrust(ctx, 3, "1.2.3.4", 2222); ok {
		t.Fatal("trust leaked across ports")
	}
	// Deleting the profile clears trust too.
	if err := st.SaveTerminalProfile(ctx, TerminalProfile{AccountID: 3, Host: "1.2.3.4", Port: 22, Username: "root"}, &TerminalSecret{Password: "x"}); err != nil {
		t.Fatalf("save profile: %v", err)
	}
	if err := st.DeleteTerminalProfile(ctx, 3); err != nil {
		t.Fatalf("delete profile: %v", err)
	}
	if _, _, ok, _ := st.GetTerminalTrust(ctx, 3, "1.2.3.4", 22); ok {
		t.Fatal("trust survived profile delete")
	}
}

func TestTerminalAuditLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTerminalTestStore(t)

	id, err := st.StartTerminalAudit(ctx, TerminalAuditEntry{AccountID: 9, SessionHash: "abc", Host: "1.2.3.4", Port: 22, Username: "root", ClientIP: "10.0.0.1"})
	if err != nil || id == 0 {
		t.Fatalf("start audit: id=%d err=%v", id, err)
	}
	if err := st.FinishTerminalAudit(ctx, id, "closed"); err != nil {
		t.Fatalf("finish audit: %v", err)
	}
	var ended int64
	var reason string
	if err := st.db.QueryRowContext(ctx, `SELECT ended_at, end_reason FROM terminal_audit WHERE id=?`, id).Scan(&ended, &reason); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if ended == 0 || reason != "closed" {
		t.Fatalf("audit not settled: ended=%d reason=%q", ended, reason)
	}
	// Finish is settle-once: a second finish must not overwrite.
	if err := st.FinishTerminalAudit(ctx, id, "other"); err != nil {
		t.Fatalf("second finish: %v", err)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT end_reason FROM terminal_audit WHERE id=?`, id).Scan(&reason); err != nil || reason != "closed" {
		t.Fatalf("audit overwritten: %q %v", reason, err)
	}
	// ClearLogs must never touch terminal_audit.
	if _, err := st.db.ExecContext(ctx, `DELETE FROM logs`); err != nil {
		t.Fatalf("clear logs simulation: %v", err)
	}
	var n int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM terminal_audit`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit rows = %d err=%v", n, err)
	}
}
