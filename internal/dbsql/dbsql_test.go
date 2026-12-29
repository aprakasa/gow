package dbsql

import (
	"strings"
	"testing"
)

func TestQuoteIdent(t *testing.T) {
	tests := []struct {
		in      string
		wantErr bool
	}{
		{"wp_blog_test", false},
		{"wp_123", false},
		{"_leading", false},
		{"", true},
		{"1leading_digit", true},
		{"has-hyphen", true},
		{"has space", true},
		{"has`backtick", true},
		{"drop;table", true},
	}
	for _, tc := range tests {
		_, err := QuoteIdent(tc.in)
		gotErr := err != nil
		if gotErr != tc.wantErr {
			t.Errorf("QuoteIdent(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
		}
	}
}

func TestEscape(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"plain", "plain"},
		{"a'b", `a\'b`},
		{`a\b`, `a\\b`},
		{"line\n", `line\n`},
	}
	for _, tc := range tests {
		got := Escape(tc.in)
		if got != tc.want {
			t.Errorf("Escape(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDBName(t *testing.T) {
	tests := []struct {
		domain, want string
	}{
		{"blog.test", "wp_blog_test"},
		{"shop.example.com", "wp_shop_example_com"},
		{"a.b", "wp_a_b"},
		{"my-shop.com", "wp_my__shop_com"},
	}
	for _, tc := range tests {
		if got := DBName(tc.domain); got != tc.want {
			t.Errorf("DBName(%q) = %q, want %q", tc.domain, got, tc.want)
		}
	}
}

func TestPassword(t *testing.T) {
	p := Password(20)
	if len(p) != 20 {
		t.Fatalf("Password(20) len=%d", len(p))
	}
	for _, c := range p {
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !ok {
			t.Fatalf("Password produced non-alphanumeric rune %q", c)
		}
	}
	// Very low probability of collision for a 20-char alphanumeric.
	if Password(20) == p {
		t.Fatalf("Password(20) returned same value twice in a row")
	}
}

func TestDBName_SafeAndUnique(t *testing.T) {
	long := strings.Repeat("a", 60)
	seen := map[string]string{}
	for _, d := range []string{"a.b.com", "a-b.com", "a--b.com", "a.b-com.id", long + ".com", long + ".net"} {
		name := DBName(d)
		if _, err := QuoteIdent(name); err != nil {
			t.Errorf("DBName(%q): %v", d, err)
		}
		if other, dup := seen[name]; dup {
			t.Errorf("%s and %s share database %q", d, other, name)
		}
		seen[name] = d
	}
}

func TestProvisionSQL(t *testing.T) {
	sql, err := ProvisionSQL("a-b.com", "pw")
	if err != nil {
		t.Fatalf("ProvisionSQL: %v", err)
	}
	for _, want := range []string{
		"CREATE DATABASE IF NOT EXISTS `wp_a__b_com`;",
		// Re-provisioning must reset the password of an existing user.
		"ALTER USER `wp_a__b_com`@'localhost' IDENTIFIED BY 'pw';",
		// Underscores are wildcards in GRANT and must be escaped.
		"GRANT ALL PRIVILEGES ON `wp\\_a\\_\\_b\\_com`.* TO `wp_a__b_com`@'localhost';",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("ProvisionSQL missing %q, got:\n%s", want, sql)
		}
	}
}
