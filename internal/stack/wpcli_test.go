package stack

import (
	"strings"
	"testing"
)

func TestWPCLI_Install(t *testing.T) {
	var calls []call
	mr := &loggingRunner{calls: &calls}

	c := WPCLI()
	if err := c.Install(ctx, mr); err != nil {
		t.Fatalf("Install() = %v", err)
	}

	foundDownload, foundChmod := false, false
	for _, c := range calls {
		if c.name == "sh" && containsAny(c.args, "wget") && containsAny(c.args, "wp-cli.phar") {
			foundDownload = true
		}
		if c.name == "chmod" && containsAny(c.args, "+x") {
			foundChmod = true
		}
	}
	if !foundDownload {
		t.Error("expected wget download call")
	}
	if !foundChmod {
		t.Error("expected chmod +x call")
	}
}

func TestWPCLI_Upgrade(t *testing.T) {
	var calls []call
	mr := &loggingRunner{calls: &calls}

	c := WPCLI()
	if err := c.Upgrade(ctx, mr); err != nil {
		t.Fatalf("Upgrade() = %v", err)
	}

	found := false
	for _, c := range calls {
		if c.name == "sh" && containsAny(c.args, "wget") {
			found = true
		}
	}
	if !found {
		t.Error("expected wget re-download call")
	}
}

func TestWPCLI_Remove(t *testing.T) {
	var calls []call
	mr := &loggingRunner{calls: &calls}

	c := WPCLI()
	if err := c.Remove(ctx, mr); err != nil {
		t.Fatalf("Remove() = %v", err)
	}

	found := false
	for _, c := range calls {
		if c.name == "rm" && containsAny(c.args, "/usr/local/bin/wp") {
			found = true
		}
	}
	if !found {
		t.Error("expected rm /usr/local/bin/wp call")
	}
}

func TestWPCLI_Purge(t *testing.T) {
	var calls []call
	mr := &loggingRunner{calls: &calls}

	c := WPCLI()
	if err := c.Purge(ctx, mr); err != nil {
		t.Fatalf("Purge() = %v", err)
	}

	found := false
	for _, c := range calls {
		if c.name == "rm" && containsAny(c.args, "/usr/local/bin/wp") {
			found = true
		}
	}
	if !found {
		t.Error("expected rm /usr/local/bin/wp call")
	}
}

func TestWPCLI_Verify(t *testing.T) {
	var calls []call
	mr := &loggingRunner{calls: &calls}

	c := WPCLI()
	if err := c.Verify(ctx, mr); err != nil {
		t.Fatalf("Verify() = %v", err)
	}

	found := false
	for _, c := range calls {
		if c.name == "test" && containsAny(c.args, "-x") && containsAny(c.args, "/usr/local/bin/wp") {
			found = true
		}
	}
	if !found {
		t.Error("expected test -x /usr/local/bin/wp call")
	}
}

func TestWPCLI_ServiceFnsAreNil(t *testing.T) {
	c := WPCLI()
	if c.StartFn != nil || c.StopFn != nil || c.RestartFn != nil || c.ReloadFn != nil {
		t.Error("WPCLI should not have service functions")
	}
	if c.MigrateFn != nil {
		t.Error("WPCLI should not have MigrateFn")
	}
}

func TestWPCommand(t *testing.T) {
	name, args, err := WPCommand("site-a-com", "/var/www/a.com", false, "plugin", "list")
	if err != nil {
		t.Fatalf("WPCommand: %v", err)
	}
	got := name + " " + strings.Join(args, " ")
	want := "setsid --wait runuser -u site-a-com -- env --chdir=/var/www/a.com HOME=/var/www/a.com " +
		"/usr/local/bin/wp --path=/var/www/a.com/htdocs plugin list"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}

	name, args, err = WPCommand("site-a-com", "/var/www/a.com", true, "shell")
	if err != nil {
		t.Fatalf("WPCommand tty: %v", err)
	}
	if name != "runuser" || args[0] != "--pty" {
		t.Errorf("interactive command should use a pty, got %s %v", name, args)
	}

	for _, user := range []string{"", "root"} {
		if _, _, err := WPCommand(user, "/var/www/a.com", false, "plugin", "list"); err == nil {
			t.Errorf("user %q: want error", user)
		}
	}
}
