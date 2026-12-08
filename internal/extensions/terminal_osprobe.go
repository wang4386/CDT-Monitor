package extensions

import (
	"context"
	"regexp"
	"strings"
	"time"
)

var osReleaseIDPattern = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,31}$`)

// probeOSRelease reads /etc/os-release over a side exec channel of an
// established terminal connection and records the distro ID behind the
// account (Plan 07 stage B: the card icon). Best-effort by design: it
// runs off the session goroutine, never touches the interactive shell,
// and every failure is silent — a host without exec support or without
// os-release simply keeps the icon it already had.
func (e *TerminalExtension) probeOSRelease(sess *terminalSession) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	sshSess, err := sess.client.NewSession()
	if err != nil {
		return
	}
	defer sshSess.Close()
	type result struct {
		out []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := sshSess.Output("cat /etc/os-release")
		done <- result{out, err}
	}()
	var out []byte
	select {
	case <-ctx.Done():
		return
	case r := <-done:
		if r.err != nil {
			return
		}
		out = r.out
	}
	osID := parseOSReleaseID(string(out))
	if osID == "" {
		return
	}
	changed, err := e.store.SetAccountOSDetected(ctx, sess.accountID, osID)
	if err != nil {
		e.logger.Debug("terminal os probe store failed", "account_id", sess.accountID, "error", err)
	} else if changed {
		e.logger.Debug("terminal os probe recorded", "account_id", sess.accountID, "os_id", osID)
	}
}

// parseOSReleaseID extracts the ID field of os-release content, falling
// back to the first ID_LIKE token. Values are lowercased and must match
// the conservative ID shape; anything else yields "".
func parseOSReleaseID(content string) string {
	var id, idLike string
	for _, line := range strings.Split(content, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		switch key {
		case "ID":
			id = value
		case "ID_LIKE":
			if fields := strings.Fields(value); len(fields) > 0 {
				idLike = fields[0]
			}
		}
	}
	for _, candidate := range []string{id, idLike} {
		if candidate = strings.ToLower(candidate); osReleaseIDPattern.MatchString(candidate) {
			return candidate
		}
	}
	return ""
}
