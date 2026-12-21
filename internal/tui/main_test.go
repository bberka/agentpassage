package tui

import (
	"os"
	"testing"

	"github.com/bberka/agentpassage/internal/service"
)

// What the stubbed desktop calls received, newest last.
var (
	testClipboard  []string
	testOpenedURLs []string
	testUninstalls int
	testService    service.StatusInfo
)

// Tests must not read the user's own agent configs, which could announce their
// MCP servers as desktop notifications.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "apx-home-")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	os.Setenv("USERPROFILE", home)
	// Nor may they write the clipboard, open a browser or change the service.
	clipboardWrite = func(text string) error { testClipboard = append(testClipboard, text); return nil }
	openBrowser = func(url string) error { testOpenedURLs = append(testOpenedURLs, url); return nil }
	serviceStatus = func() service.StatusInfo { return testService }
	serviceUninstall = func() error { testUninstalls++; return nil }
	sandboxOS = "linux" // the menu is the same wherever the tests run
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
