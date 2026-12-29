package stack

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// WPCLIBinPath is the on-disk location of the wp-cli binary.
const WPCLIBinPath = "/usr/local/bin/wp"

// WPCommand builds the command that runs WP-CLI for a site as the site's own
// system user. WP-CLI executes the site's PHP, so it must never run as root: a
// compromised site would otherwise take over the server the next time an
// operator (or gow itself) touched it.
//
// The command starts in the site root with HOME set to it, because site users
// have no home directory and cannot read root's working directory.
//
// tty selects how the child is kept away from the operator's terminal, where
// it could otherwise inject keystrokes into root's shell: interactive commands
// get their own pseudo-terminal, everything else a new session.
func WPCommand(unixUser, siteRoot string, tty bool, args ...string) (string, []string, error) {
	if unixUser == "" || unixUser == "root" {
		return "", nil, errors.New("site has no dedicated system user; run: gow site update <domain> --isolate")
	}
	var cmd []string
	if tty {
		cmd = []string{"runuser", "--pty", "-u", unixUser, "--"}
	} else {
		cmd = []string{"setsid", "--wait", "runuser", "-u", unixUser, "--"}
	}
	cmd = append(cmd, "env", "--chdir="+siteRoot, "HOME="+siteRoot,
		WPCLIBinPath, "--path="+filepath.Join(siteRoot, "htdocs"))
	cmd = append(cmd, args...)
	return cmd[0], cmd[1:], nil
}

// RunWP runs a non-interactive WP-CLI command as the site's system user.
func RunWP(ctx context.Context, r Runner, unixUser, siteRoot string, args ...string) error {
	name, full, err := WPCommand(unixUser, siteRoot, false, args...)
	if err != nil {
		return err
	}
	return r.Run(ctx, name, full...)
}

// WPCLI returns the WP-CLI stack component.
func WPCLI() Component {
	return Component{
		Name: "wpcli",
		InstallFn: func(ctx context.Context, r Runner) error {
			ensurePHPInPath(ctx, r)
			if err := r.Run(ctx, "sh", "-c",
				"wget -qO "+WPCLIBinPath+" https://raw.githubusercontent.com/wp-cli/builds/gh-pages/phar/wp-cli.phar"); err != nil {
				return fmt.Errorf("download: %w", err)
			}
			return r.Run(ctx, "chmod", "+x", WPCLIBinPath)
		},
		UpgradeFn: func(ctx context.Context, r Runner) error {
			if err := r.Run(ctx, "sh", "-c",
				"wget -qO "+WPCLIBinPath+" https://raw.githubusercontent.com/wp-cli/builds/gh-pages/phar/wp-cli.phar"); err != nil {
				return fmt.Errorf("download: %w", err)
			}
			return r.Run(ctx, "chmod", "+x", WPCLIBinPath)
		},
		RemoveFn: func(ctx context.Context, r Runner) error {
			return r.Run(ctx, "rm", "-f", WPCLIBinPath)
		},
		PurgeFn: func(ctx context.Context, r Runner) error {
			return r.Run(ctx, "rm", "-f", WPCLIBinPath)
		},
		VerifyFn: func(ctx context.Context, r Runner) error {
			return r.Run(ctx, "test", "-x", WPCLIBinPath)
		},
		StatusFn: func(ctx context.Context, r Runner) (string, error) {
			out, err := r.Output(ctx, "sh", "-c", "php "+WPCLIBinPath+" --version --allow-root 2>&1 | head -1")
			if err != nil {
				return "", nil //nolint:nilerr // wp-cli not installed yet
			}
			return strings.TrimSpace(out), nil
		},
	}
}
