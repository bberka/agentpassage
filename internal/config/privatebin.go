package config

import (
	"os"
	"path/filepath"
)

// PrivateBinDir is the folder where apx keeps tools it should find before
// anything on the system PATH, such as its own copy of agy.
func PrivateBinDir() (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "bin"), nil
}

// PrependPrivateBin puts PrivateBinDir first on this process's PATH when the
// folder exists, so every lookup and child process finds those tools first and
// they need not be installed globally. It does nothing twice.
func PrependPrivateBin() {
	dir, err := PrivateBinDir()
	if err != nil {
		return
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return
	}
	cur := os.Getenv("PATH")
	for _, p := range filepath.SplitList(cur) {
		if p == dir {
			return
		}
	}
	if cur == "" {
		_ = os.Setenv("PATH", dir)
		return
	}
	_ = os.Setenv("PATH", dir+string(os.PathListSeparator)+cur)
}
