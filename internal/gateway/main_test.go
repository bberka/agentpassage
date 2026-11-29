package gateway

import (
	"os"
	"strconv"
	"testing"
)

const startHelperEnv = "APX_TEST_START_RUNS"

// Tests must not read the user's own agent configs, which could announce their
// MCP servers as desktop notifications.
//
// The test binary is also the start command of the start_command tests: with
// startHelperEnv set it adds a line to that file and exits with the status it
// is given, running no tests.
func TestMain(m *testing.M) {
	if file := os.Getenv(startHelperEnv); file != "" {
		if f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString("run\n")
			_ = f.Close()
		}
		code, _ := strconv.Atoi(os.Args[1])
		os.Exit(code)
	}
	home, err := os.MkdirTemp("", "apx-home-")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
