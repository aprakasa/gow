package site

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aprakasa/gow/internal/allocator"
	"github.com/aprakasa/gow/internal/ols"
	"github.com/aprakasa/gow/internal/stack"
	"github.com/aprakasa/gow/internal/state"
	"github.com/aprakasa/gow/internal/system"
	"github.com/aprakasa/gow/internal/testmock"
)

// recordingRunner records all Run calls and always succeeds. It executes
// filesystem-affecting commands (cp) for real so flows that depend on files
// appearing on disk — like clone/restore rewriting wp-config.php — work
// end-to-end in tests without needing to mock every downstream read.
type recordingRunner struct {
	commands [][]string
	stdins   []string
}

func (r *recordingRunner) Run(_ context.Context, name string, args ...string) error {
	r.commands = append(r.commands, append([]string{name}, args...))
	if name == "cp" {
		return exec.Command(name, args...).Run() //nolint:gosec // test fixture; args come from test code
	}
	return nil
}

func (r *recordingRunner) Output(_ context.Context, name string, args ...string) (string, error) {
	r.commands = append(r.commands, append([]string{name}, args...))
	return "", nil
}

func (r *recordingRunner) Stream(_ context.Context, stdin io.Reader, _, _ io.Writer, name string, args ...string) error {
	r.commands = append(r.commands, append([]string{name}, args...))
	if stdin != nil {
		b, _ := io.ReadAll(stdin) //nolint:errcheck // test mock
		r.stdins = append(r.stdins, string(b))
	}
	return nil
}

// Verify recordingRunner satisfies stack.Runner at compile time.
var _ stack.Runner = (*recordingRunner)(nil)

// isWPCmd reports whether a recorded command invoked wp-cli.
func isWPCmd(cmd []string) bool {
	return slices.Contains(cmd, stack.WPCLIBinPath)
}

// assertNoRootWP fails if any recorded wp-cli call would run as root.
func assertNoRootWP(t *testing.T, cmds [][]string, wantUser string) {
	t.Helper()
	seen := false
	for _, cmd := range cmds {
		if !isWPCmd(cmd) {
			continue
		}
		seen = true
		all := strings.Join(cmd, " ")
		if !strings.Contains(all, "runuser -u "+wantUser+" -- ") || strings.Contains(all, "--allow-root") {
			t.Errorf("wp-cli should run as %s, got: %s", wantUser, all)
		}
	}
	if !seen {
		t.Error("no wp-cli call recorded")
	}
}

// setupManagerWithRunner creates a Manager with a custom runner for tests that
// need to inspect command invocations.
func setupManagerWithRunner(t *testing.T, runner stack.Runner) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := state.Open(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	confDir := filepath.Join(dir, "conf")
	if err := os.MkdirAll(confDir, 0o755); err != nil { //nolint:gosec // test dir
		t.Fatalf("mkdir conf: %v", err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "httpd_config.conf"), []byte(baseOLSConf), 0o644); err != nil { //nolint:gosec // test config
		t.Fatalf("write httpd_config: %v", err)
	}
	webRoot := filepath.Join(dir, "www")
	if err := os.MkdirAll(webRoot, 0o755); err != nil { //nolint:gosec // test dir
		t.Fatalf("mkdir www: %v", err)
	}
	ctrl := ols.NewController(testmock.WriteMock(t, "exit 0"))
	mgr := NewManager(store, ctrl, system.Specs{TotalRAMMB: 8192, CPUCores: 4}, allocator.DefaultPolicy(), confDir, webRoot, runner)
	mgr.logDir = filepath.Join(dir, "logs")
	mgr.SetLogrotateConfPath(filepath.Join(dir, "etc", "logrotate.d", "gow"))
	return mgr, dir
}

func TestEnableSSL_Success(t *testing.T) {
	ctx := context.Background()
	rr := &recordingRunner{}
	m, dir := setupManagerWithRunner(t, rr)
	if err := os.MkdirAll(filepath.Join(dir, "www", "ssl.test", "htdocs"), 0o755); err != nil { //nolint:gosec // test dir
		t.Fatalf("mkdir htdocs: %v", err)
	}

	if err := m.store.Add(state.Site{
		Name:       "ssl.test",
		Type:       "wp",
		UnixUser:   "site-user",
		PHPVersion: "83",
		Preset:     "standard",
	}); err != nil {
		t.Fatalf("store.Add: %v", err)
	}

	if err := m.EnableSSL(ctx, "ssl.test", SSLOptions{Email: "admin@ssl.test"}); err != nil {
		t.Fatalf("EnableSSL() = %v", err)
	}

	s, _ := m.store.Find("ssl.test")
	if !s.SSLEnabled {
		t.Error("SSLEnabled should be true")
	}
	if s.CertPath != "/etc/letsencrypt/live/ssl.test/fullchain.pem" {
		t.Errorf("CertPath = %q", s.CertPath)
	}
	if s.KeyPath != "/etc/letsencrypt/live/ssl.test/privkey.pem" {
		t.Errorf("KeyPath = %q", s.KeyPath)
	}

	found := false
	for _, cmd := range rr.commands {
		if len(cmd) > 0 && cmd[0] == "certbot" {
			found = true
			all := strings.Join(cmd, " ")
			if !strings.Contains(all, "--webroot") {
				t.Error("certbot should use --webroot")
			}
			if !strings.Contains(all, "admin@ssl.test") {
				t.Error("certbot should use provided email")
			}
			if strings.Contains(all, "--test-cert") {
				t.Error("should not use --test-cert when staging=false")
			}
			break
		}
	}
	if !found {
		t.Error("certbot was not called")
	}

	var forceSSLFound bool
	for _, cmd := range rr.commands {
		if isWPCmd(cmd) {
			all := strings.Join(cmd, " ")
			if strings.Contains(all, "FORCE_SSL_ADMIN") {
				forceSSLFound = true
			}
		}
	}
	if !forceSSLFound {
		t.Error("wp config set FORCE_SSL_ADMIN should be called")
	}
}

func TestEnableSSL_Staging(t *testing.T) {
	ctx := context.Background()
	rr := &recordingRunner{}
	m, dir := setupManagerWithRunner(t, rr)
	if err := os.MkdirAll(filepath.Join(dir, "www", "ssl.test", "htdocs"), 0o755); err != nil { //nolint:gosec // test dir
		t.Fatalf("mkdir htdocs: %v", err)
	}

	if err := m.store.Add(state.Site{Name: "ssl.test", Type: "wp", UnixUser: "site-user", PHPVersion: "83", Preset: "standard"}); err != nil {
		t.Fatalf("store.Add: %v", err)
	}

	if err := m.EnableSSL(ctx, "ssl.test", SSLOptions{Email: "admin@ssl.test", Staging: true}); err != nil {
		t.Fatalf("EnableSSL() = %v", err)
	}

	found := false
	for _, cmd := range rr.commands {
		if len(cmd) > 0 && cmd[0] == "certbot" {
			all := strings.Join(cmd, " ")
			if strings.Contains(all, "--test-cert") {
				found = true
			}
			break
		}
	}
	if !found {
		t.Error("certbot should include --test-cert for staging")
	}
}

func TestEnableSSL_SiteNotFound(t *testing.T) {
	ctx := context.Background()
	m, _ := setupManagerWithRunner(t, &recordingRunner{})

	err := m.EnableSSL(ctx, "nope.test", SSLOptions{Email: "admin@test.com"})
	if err == nil {
		t.Fatal("expected error for nonexistent site")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error = %q, want 'not found'", err.Error())
	}
}

// seedSSLSite is a small helper used by the wildcard/DNS tests. The site
// name is fixed because every test in this group targets the same fake site.
const sslTestSite = "ssl.test"

func seedSSLSite(t *testing.T, m *Manager, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "www", sslTestSite, "htdocs"), 0o755); err != nil { //nolint:gosec // test dir
		t.Fatalf("mkdir htdocs: %v", err)
	}
	if err := m.store.Add(state.Site{Name: sslTestSite, Type: "wp", UnixUser: "site-user", PHPVersion: "83", Preset: "standard"}); err != nil {
		t.Fatalf("store.Add: %v", err)
	}
}

// redirectDNSCredsDir points dnsCredsDir at a temp dir for the duration of
// the test, so we can create and remove fake INI files without touching
// /etc/gow/dns.
func redirectDNSCredsDir(t *testing.T) string {
	t.Helper()
	orig := dnsCredsDir
	tmp := t.TempDir()
	dnsCredsDir = tmp
	t.Cleanup(func() { dnsCredsDir = orig })
	return tmp
}

func findCertbotCmd(t *testing.T, cmds [][]string) []string {
	t.Helper()
	for _, cmd := range cmds {
		if len(cmd) > 0 && cmd[0] == "certbot" {
			return cmd
		}
	}
	t.Fatal("certbot was not invoked")
	return nil
}

func TestEnableSSL_Wildcard_RequiresDNS(t *testing.T) {
	ctx := context.Background()
	m, dir := setupManagerWithRunner(t, &recordingRunner{})
	seedSSLSite(t, m, dir)

	err := m.EnableSSL(ctx, "ssl.test", SSLOptions{Email: "a@b.c", Wildcard: true})
	if err == nil {
		t.Fatal("expected error when --wildcard used without --dns")
	}
	if !strings.Contains(err.Error(), "requires --dns") {
		t.Errorf("error = %q, want 'requires --dns'", err.Error())
	}
}

func TestEnableSSL_DNS_UnsupportedProvider(t *testing.T) {
	ctx := context.Background()
	m, dir := setupManagerWithRunner(t, &recordingRunner{})
	seedSSLSite(t, m, dir)

	err := m.EnableSSL(ctx, "ssl.test", SSLOptions{Email: "a@b.c", DNS: "route53"})
	if err == nil {
		t.Fatal("expected error for unsupported --dns provider")
	}
	if !strings.Contains(err.Error(), "unsupported") {
		t.Errorf("error = %q, want 'unsupported'", err.Error())
	}
}

func TestEnableSSL_DNS_MissingCredsFile(t *testing.T) {
	ctx := context.Background()
	m, dir := setupManagerWithRunner(t, &recordingRunner{})
	seedSSLSite(t, m, dir)
	redirectDNSCredsDir(t) // empty dir — creds file absent

	err := m.EnableSSL(ctx, "ssl.test", SSLOptions{Email: "a@b.c", DNS: "cloudflare"})
	if err == nil {
		t.Fatal("expected error when creds file missing")
	}
	if !strings.Contains(err.Error(), "DNS credentials") {
		t.Errorf("error = %q, want 'DNS credentials'", err.Error())
	}
}

func TestEnableSSL_Wildcard_Cloudflare_InvokesCertbot(t *testing.T) {
	ctx := context.Background()
	rr := &recordingRunner{}
	m, dir := setupManagerWithRunner(t, rr)
	seedSSLSite(t, m, dir)

	credsDir := redirectDNSCredsDir(t)
	credsPath := filepath.Join(credsDir, "cloudflare.ini")
	if err := os.WriteFile(credsPath, []byte("dns_cloudflare_api_token = fake\n"), 0o600); err != nil { //nolint:gosec // test file
		t.Fatalf("write creds: %v", err)
	}

	if err := m.EnableSSL(ctx, "ssl.test", SSLOptions{
		Email:    "a@b.c",
		Wildcard: true,
		DNS:      "cloudflare",
	}); err != nil {
		t.Fatalf("EnableSSL() = %v", err)
	}

	installed := slices.ContainsFunc(rr.commands, func(c []string) bool {
		return strings.Join(c, " ") == "apt-get install -y python3-certbot-dns-cloudflare"
	})
	if !installed {
		t.Error("missing certbot DNS plugin should be installed")
	}

	cmd := findCertbotCmd(t, rr.commands)
	all := strings.Join(cmd, " ")
	if !strings.Contains(all, "--dns-cloudflare") {
		t.Error("certbot should use --dns-cloudflare")
	}
	if !strings.Contains(all, "--dns-cloudflare-credentials "+credsPath) {
		t.Errorf("certbot should point at creds file, got: %s", all)
	}
	if !strings.Contains(all, "-d ssl.test") || !strings.Contains(all, "-d *.ssl.test") {
		t.Errorf("certbot should request apex + wildcard, got: %s", all)
	}
	if strings.Contains(all, "--webroot") {
		t.Error("DNS-01 path should not fall back to --webroot")
	}
}

func TestEnableSSL_HSTS_PersistsOnSite(t *testing.T) {
	ctx := context.Background()
	rr := &recordingRunner{}
	m, dir := setupManagerWithRunner(t, rr)
	seedSSLSite(t, m, dir)

	if err := m.EnableSSL(ctx, "ssl.test", SSLOptions{Email: "a@b.c", HSTS: true}); err != nil {
		t.Fatalf("EnableSSL() = %v", err)
	}
	got, _ := m.store.Find("ssl.test")
	if !got.HSTS {
		t.Error("Site.HSTS should be true after EnableSSL with HSTS: true")
	}
}

func TestEnableSSL_RollsBackStateWhenForceSSLAdminFails(t *testing.T) {
	ctx := context.Background()
	rr := &selectiveFailRunner{
		failOn: []string{"FORCE_SSL_ADMIN"},
		failed: fmt.Errorf("wp-cli failed"),
	}
	m, dir := setupManagerWithRunner(t, rr)
	seedSSLSite(t, m, dir)

	err := m.EnableSSL(ctx, "ssl.test", SSLOptions{Email: "a@b.c"})
	if err == nil {
		t.Fatal("expected error when FORCE_SSL_ADMIN fails")
	}
	if !strings.Contains(err.Error(), "FORCE_SSL_ADMIN") {
		t.Errorf("error = %q, want 'FORCE_SSL_ADMIN'", err.Error())
	}

	// Verify state was rolled back: SSLEnabled should still be false.
	got, _ := m.store.Find("ssl.test")
	if got.SSLEnabled {
		t.Error("SSLEnabled should be false after rollback")
	}
	if got.CertPath != "" {
		t.Errorf("CertPath should be empty after rollback, got %q", got.CertPath)
	}
	if got.KeyPath != "" {
		t.Errorf("KeyPath should be empty after rollback, got %q", got.KeyPath)
	}
}

func TestEnableSSL_RunsWPAsSiteUser(t *testing.T) {
	rr := &recordingRunner{}
	m, dir := setupManagerWithRunner(t, rr)
	seedSSLSite(t, m, dir)
	if err := m.EnableSSL(context.Background(), sslTestSite, SSLOptions{Email: "a@b.c"}); err != nil {
		t.Fatalf("EnableSSL() = %v", err)
	}
	assertNoRootWP(t, rr.commands, "site-user")
}

func TestEnableSSL_NonWP_SkipsWPCLI(t *testing.T) {
	for _, typ := range []string{"html", "php"} {
		t.Run(typ, func(t *testing.T) {
			rr := &recordingRunner{}
			m, _ := setupManagerWithRunner(t, rr)
			if err := m.store.Add(state.Site{Name: "plain.test", Type: typ, PHPVersion: "83", Preset: "standard"}); err != nil {
				t.Fatalf("store.Add: %v", err)
			}
			if err := m.EnableSSL(context.Background(), "plain.test", SSLOptions{Email: "a@b.c"}); err != nil {
				t.Fatalf("EnableSSL() = %v", err)
			}
			if s, _ := m.store.Find("plain.test"); !s.SSLEnabled {
				t.Error("SSLEnabled should be true")
			}
			for _, cmd := range rr.commands {
				if isWPCmd(cmd) {
					t.Errorf("unexpected wp-cli call: %v", cmd)
				}
			}
		})
	}
}

func TestEnableSSL_WPWithoutUser_FailsBeforeCertbot(t *testing.T) {
	rr := &recordingRunner{}
	m, _ := setupManagerWithRunner(t, rr)
	if err := m.store.Add(state.Site{Name: "old.test", Type: "wp", PHPVersion: "83", Preset: "standard"}); err != nil {
		t.Fatalf("store.Add: %v", err)
	}
	err := m.EnableSSL(context.Background(), "old.test", SSLOptions{Email: "a@b.c"})
	if err == nil || !strings.Contains(err.Error(), "--isolate") {
		t.Fatalf("EnableSSL() = %v, want --isolate hint", err)
	}
	if len(rr.commands) != 0 {
		t.Errorf("nothing should run, got %v", rr.commands)
	}
}
