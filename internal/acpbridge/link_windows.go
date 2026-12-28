//go:build windows

package acpbridge

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/bberka/agentpassage/internal/procutil"
)

// createHarnessDirLink creates a directory symlink when allowed, falling back
// to an NTFS directory junction (mklink /J) when unprivileged symlink creation
// is unavailable on Windows.
func createHarnessDirLink(target, link string) error {
	if err := os.Symlink(target, link); err == nil {
		return nil
	} else {
		cmd := procutil.HideWindow(exec.Command("cmd", "/c", "mklink", "/J", link, target))
		if out, jerr := cmd.CombinedOutput(); jerr != nil {
			return fmt.Errorf("%w (junction fallback failed: %s: %v)", err, strings.TrimSpace(string(out)), jerr)
		}
		return nil
	}
}
