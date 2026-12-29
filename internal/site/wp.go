package site

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/aprakasa/gow/internal/stack"
)

// WP runs wp-cli against the site's document root as the site's system user,
// with stdio passthrough so interactive commands (wp shell, wp db cli) and
// paginated output work. `--path=<docroot>` is prepended to the user's args.
// For multisite, the caller is responsible for passing `--url=<blog>` since
// only the user knows which blog context they want.
func (m *Manager) WP(ctx context.Context, name string, stdin io.Reader, stdout, stderr io.Writer, args []string) error {
	s, ok := m.store.Find(name)
	if !ok {
		return fmt.Errorf("site: wp %s: not found", name)
	}
	if siteType(s) == "html" {
		return fmt.Errorf("site: wp %s: not applicable for html sites", name)
	}

	// A pseudo-terminal rewrites line endings and merges stderr into stdout, so
	// only use one when nothing is redirected.
	tty := isTTY(stdin) && isTTY(stdout) && isTTY(stderr)
	bin, full, err := stack.WPCommand(s.UnixUser, filepath.Join(m.webRoot, name), tty, args...)
	if err != nil {
		return fmt.Errorf("site: wp %s: %w", name, err)
	}
	if err := m.runner.Stream(ctx, stdin, stdout, stderr, bin, full...); err != nil {
		return fmt.Errorf("site: wp %s: %w", name, err)
	}
	return nil
}

// isTTY reports whether v is a file attached to a terminal.
func isTTY(v any) bool {
	f, ok := v.(*os.File)
	if !ok || f == nil {
		return false
	}
	_, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ) //nolint:gosec // fd fits in int on all supported platforms
	return err == nil
}
