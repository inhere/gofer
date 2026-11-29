// Package privfile restricts a file that holds secrets to the current user.
//
// On Unix the permission bits (0600) written by the caller already do that and these
// functions do nothing. On Windows a mode has no effect on the ACL, so the inherited
// entries are removed and only the current user is granted access (icacls); a failure is
// an error, never a silently left-open file.
package privfile

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strings"

	"github.com/inhere/gofer/internal/procattr"
)

// Access is the right the current user keeps on a secured file (an icacls grant code).
type Access string

const (
	// Read leaves the owner a read-only file (a private key nobody rewrites in place).
	Read Access = "R"
	// Full leaves the owner full control (a file that is edited or rewritten later).
	Full Access = "F"
)

// Secure removes the inherited ACL entries of path and grants only the current user the
// given access. A no-op outside Windows.
func Secure(path string, access Access) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	name, err := currentUser()
	if err != nil {
		return fmt.Errorf("resolve current Windows user for private file ACL: %w", err)
	}
	return runIcacls(path, "tighten private file ACL", "/inheritance:r", "/grant:r", name+":"+string(access))
}

// Prepare gives the current user full control of an EXISTING path, so a file a previous
// Secure(…, Read) made read-only can be rewritten. Absent files and non-Windows are no-ops.
func Prepare(path string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect existing private file ACL: %w", err)
	}
	name, err := currentUser()
	if err != nil {
		return fmt.Errorf("resolve current Windows user for private file rewrite: %w", err)
	}
	return runIcacls(path, "prepare private file rewrite", "/grant:r", name+":F")
}

func currentUser() (string, error) {
	current, err := user.Current()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(current.Username) == "" {
		return "", errors.New("empty user name")
	}
	return current.Username, nil
}

func runIcacls(path, what string, args ...string) error {
	cmd := exec.Command("icacls", append([]string{path}, args...)...)
	procattr.Background(cmd)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w (%s)", what, err, strings.TrimSpace(string(output)))
	}
	return nil
}
