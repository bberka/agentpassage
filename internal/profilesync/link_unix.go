//go:build !windows

package profilesync

import "os"

func createDirLink(target, link string) error {
	return os.Symlink(target, link)
}
