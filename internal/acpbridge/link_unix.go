//go:build !windows

package acpbridge

import "os"

func createHarnessDirLink(target, link string) error {
	return os.Symlink(target, link)
}
