// Package dbsql holds the small helpers for generating and quoting MariaDB
// identifiers, literals, and site-derived names. These live in one place so
// every caller uses the same strict validation rules — a lenient fallback in
// one package silently mangling names while another errors out is the exact
// foot-gun this package exists to prevent.
package dbsql

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"regexp"
	"strings"
)

// identifier matches names safe to interpolate between MariaDB backticks:
// starts with letter or underscore, 1–64 chars, no backticks or whitespace.
var identifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)

// QuoteIdent wraps an identifier in backticks after verifying it matches a
// conservative allowlist. Callers that build SQL via fmt.Sprintf should use
// this instead of hand-quoting so an unvalidated caller cannot slip an
// injection through.
func QuoteIdent(name string) (string, error) {
	if !identifier.MatchString(name) {
		return "", fmt.Errorf("dbsql: unsafe identifier %q", name)
	}
	return "`" + name + "`", nil
}

// Escape escapes a MariaDB string literal for use between single quotes.
// Callers still supply the surrounding quotes.
func Escape(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`'`, `\'`,
		"\x00", `\0`,
		"\n", `\n`,
	)
	return r.Replace(s)
}

// maxDBNameLen is MariaDB's limit for database names.
const maxDBNameLen = 64

// DBName returns the MariaDB database name for a domain. The callers validate
// the domain via app.ValidateDomain before we get here, so the result is
// always a safe identifier.
//
// Dots become one underscore and hyphens two, which keeps names distinct:
// domains contain no underscores, and a dot is never next to a hyphen. Names
// over the MariaDB limit are shortened with a hash of the domain.
func DBName(domain string) string {
	name := "wp_" + strings.NewReplacer(".", "_", "-", "__").Replace(domain)
	if len(name) <= maxDBNameLen {
		return name
	}
	sum := sha256.Sum256([]byte(domain))
	suffix := "_" + hex.EncodeToString(sum[:8])
	return name[:maxDBNameLen-len(suffix)] + suffix
}

// ProvisionSQL returns the statements that create a site's database and its
// user, both named DBName(domain). It is safe to re-run: an existing user gets
// the new password, which CREATE USER IF NOT EXISTS alone would not do.
//
// The result contains the password, so pass it on stdin, never in argv.
func ProvisionSQL(domain, pass string) (string, error) {
	name := DBName(domain)
	ident, err := QuoteIdent(name)
	if err != nil {
		return "", err
	}
	// "_" is a single-character wildcard in GRANT ... ON db.*, so it must be
	// escaped or the user could also reach similarly named databases.
	grantDB := "`" + strings.ReplaceAll(name, "_", `\_`) + "`"
	account := ident + "@'localhost'"
	qPass := Escape(pass)
	return "CREATE DATABASE IF NOT EXISTS " + ident + "; " +
		"CREATE USER IF NOT EXISTS " + account + " IDENTIFIED BY '" + qPass + "'; " +
		"ALTER USER " + account + " IDENTIFIED BY '" + qPass + "'; " +
		"GRANT ALL PRIVILEGES ON " + grantDB + ".* TO " + account + "; " +
		"FLUSH PRIVILEGES;", nil
}

const passwordChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// Password returns a cryptographically random alphanumeric string of length n.
func Password(n int) string {
	buf := make([]byte, n)
	for i := range buf {
		x, _ := rand.Int(rand.Reader, big.NewInt(int64(len(passwordChars))))
		buf[i] = passwordChars[x.Int64()]
	}
	return string(buf)
}
