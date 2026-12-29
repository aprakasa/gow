package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/aprakasa/gow/internal/site"
	"github.com/aprakasa/gow/internal/stack"
)

// installRunner is a stack.Runner used by the WordPress install regression
// test. It records every Run/Output/Stream call and the stdin payload of any
// Stream call. It also fakes the side effects the test depends on: writing a
// stub wp-config.php when it sees `wp config create`, and returning the
// requested admin username when it sees `wp user get`.
type installRunner struct {
	docRoot  string
	commands [][]string
	stdins   []string
}

func (r *installRunner) record(name string, args []string) {
	r.commands = append(r.commands, append([]string{name}, args...))
}

// stubWPConfig is what wp-cli would write when `wp config create` runs. The
// test only needs the DB_PASSWORD line present so writeWPConfigPasswordDirect
// can replace it with the real password.
const stubWPConfig = "<?php\ndefine('DB_PASSWORD', 'placeholder');\n"

func (r *installRunner) Run(_ context.Context, name string, args ...string) error {
	r.record(name, args)
	if isWPConfigCreate(name, args) {
		if err := os.MkdirAll(r.docRoot, 0o755); err != nil { //nolint:gosec // test dir
			return err
		}
		return os.WriteFile(filepath.Join(r.docRoot, "wp-config.php"), []byte(stubWPConfig), 0o644) //nolint:gosec // test stub
	}
	return nil
}

func (r *installRunner) Output(_ context.Context, name string, args ...string) (string, error) {
	r.record(name, args)
	// installWordPress verifies the admin user via:
	//   wp user get <user> --field=user_login
	// Return the requested username so the verify check passes.
	if wp := wpArgs(name, args); len(wp) >= 3 && wp[0] == "user" && wp[1] == "get" {
		return wp[2] + "\n", nil
	}
	return "", nil
}

func (r *installRunner) Stream(_ context.Context, stdin io.Reader, _, _ io.Writer, name string, args ...string) error {
	r.record(name, args)
	if stdin != nil {
		b, _ := io.ReadAll(stdin) //nolint:errcheck // test mock
		r.stdins = append(r.stdins, string(b))
	}
	return nil
}

var _ stack.Runner = (*installRunner)(nil)

// wpArgs returns the wp-cli arguments of a command, without the leading
// --path, or nil when the command does not invoke wp-cli.
func wpArgs(name string, args []string) []string {
	full := append([]string{name}, args...)
	i := slices.Index(full, stack.WPCLIBinPath)
	if i < 0 {
		return nil
	}
	rest := full[i+1:]
	if len(rest) > 0 && strings.HasPrefix(rest[0], "--path=") {
		rest = rest[1:]
	}
	return rest
}

func isWPConfigCreate(name string, args []string) bool {
	wp := wpArgs(name, args)
	return len(wp) >= 2 && wp[0] == "config" && wp[1] == "create"
}

var dbPassRE = regexp.MustCompile(`define\(\s*'DB_PASSWORD'\s*,\s*'([^']+)'\s*\)`)

// TestInstallWordPress_DBPasswordNeverInArgv is the regression test for commit
// 16c262e ("avoid exposing DB password in argv during WordPress install").
// The generated DB password must:
//   - never appear in any recorded argv
//   - appear inside a Stream stdin payload alongside `IDENTIFIED BY`
//
// If this fails, someone reverted the hardening — likely by changing the
// CREATE USER SQL back to `mariadb -e <sql>` or by switching to
// `wp config set DB_PASSWORD <pass>`.
func TestInstallWordPress_DBPasswordNeverInArgv(t *testing.T) {
	dir := t.TempDir()
	webRoot := filepath.Join(dir, "www")
	docRoot := filepath.Join(webRoot, "test.example", "htdocs")
	if err := os.MkdirAll(docRoot, 0o755); err != nil { //nolint:gosec // test dir
		t.Fatalf("mkdir docRoot: %v", err)
	}

	// Redirect cron writes to a tempdir so the test does not touch /etc/cron.d.
	origCronDir := cronDir
	cronDir = filepath.Join(dir, "cron.d")
	t.Cleanup(func() { cronDir = origCronDir })

	r := &installRunner{docRoot: docRoot}

	// cacheMode "none" skips the LSCache plugin install, keeping the test
	// focused on the credential-handling path.
	if err := installWordPress(io.Discard, context.Background(), r, "test.example", webRoot, "none", ""); err != nil {
		t.Fatalf("installWordPress() = %v", err)
	}

	// Read the password the install actually generated and persisted.
	cfg, err := os.ReadFile(filepath.Join(docRoot, "wp-config.php")) //nolint:gosec // test file
	if err != nil {
		t.Fatalf("read wp-config: %v", err)
	}
	match := dbPassRE.FindSubmatch(cfg)
	if match == nil {
		t.Fatalf("DB_PASSWORD not found in wp-config.php; content:\n%s", cfg)
	}
	dbPass := string(match[1])
	if dbPass == "" || dbPass == "placeholder" {
		t.Fatalf("expected freshly generated DB password in wp-config.php, got %q", dbPass)
	}

	// Negative: must not leak into any subprocess argv.
	for _, cmd := range r.commands {
		for i, a := range cmd {
			if strings.Contains(a, dbPass) {
				t.Fatalf("DB password leaked in argv at index %d:\n  cmd: %v\n  password must be delivered via stdin only", i, cmd)
			}
		}
	}

	// Positive: must appear inside a Stream stdin payload, in a CREATE USER
	// statement. Confirms the credential really did travel via stdin.
	var found bool
	for _, s := range r.stdins {
		if strings.Contains(s, dbPass) && strings.Contains(s, "IDENTIFIED BY") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("DB password not found in any Stream stdin; expected CREATE USER ... IDENTIFIED BY '<pass>' delivered via stdin")
	}
}

// The admin password must reach wp-cli on stdin, and every wp-cli call must run
// as the site user.
func TestInstallWordPress_AdminPasswordOnStdinAsSiteUser(t *testing.T) {
	for _, multisite := range []string{"", "subdomain"} {
		t.Run("multisite="+multisite, func(t *testing.T) {
			dir := redirectCronDir(t)
			webRoot := filepath.Join(dir, "www")
			r := &installRunner{docRoot: filepath.Join(webRoot, "my-shop.example", "htdocs")}
			var out strings.Builder
			if err := installWordPress(&out, context.Background(), r, "my-shop.example", webRoot, "lscache", multisite); err != nil {
				t.Fatalf("installWordPress() = %v", err)
			}
			m := regexp.MustCompile(`Password: (\S+)`).FindStringSubmatch(out.String())
			if m == nil {
				t.Fatalf("no password in output:\n%s", out.String())
			}
			if !slices.Contains(r.stdins, m[1]+"\n") {
				t.Error("admin password was not delivered on stdin")
			}
			user := site.UserName("my-shop.example")
			for _, cmd := range r.commands {
				all := strings.Join(cmd, " ")
				if strings.Contains(all, m[1]) {
					t.Errorf("admin password leaked in argv: %v", cmd)
				}
				if slices.Contains(cmd, stack.WPCLIBinPath) &&
					(!strings.Contains(all, "runuser -u "+user+" -- ") || strings.Contains(all, "--allow-root")) {
					t.Errorf("wp-cli should run as %s: %s", user, all)
				}
			}
		})
	}
}

type failingStreamRunner struct{ installRunner }

func (failingStreamRunner) Stream(_ context.Context, stdin io.Reader, stdout, _ io.Writer, _ string, _ ...string) error {
	pass, _ := io.ReadAll(stdin) //nolint:errcheck // test mock
	quoted := strings.ReplaceAll(strings.TrimSpace(string(pass)), "'", `'\''`)
	_, _ = io.WriteString(stdout, "wp core install --admin_password='"+quoted+"'\nError: boom")
	return errors.New("exit 1")
}

func TestInstallWithPassword_RedactsPasswordInError(t *testing.T) {
	err := installWithPassword(context.Background(), &failingStreamRunner{}, "site-a", "/var/www/a", "s3c'ret", []string{"core", "install"})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want wp-cli output", err)
	}
	if strings.Contains(err.Error(), "s3c") {
		t.Errorf("password leaked in error: %v", err)
	}
}
