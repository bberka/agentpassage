package alerts

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

// Delivery failures reach the error hook, without the webhook URL's token.
func TestDeliveryFailuresAreReported(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no notify-send / osascript
	n := New(config.AlertsConfig{Enabled: true, Desktop: true, WebhookURL: "http://127.0.0.1:1/hook/s3cret"})
	errs := make(chan error, 2)
	n.SetErrorHook(func(err error) { errs <- err })
	n.Notify("k", Event{Title: "t", Message: "m"})

	want := 1
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		want = 2
	}
	for range want {
		select {
		case err := <-errs:
			if strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("webhook token leaked: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("delivery failure not reported")
		}
	}
}

func TestDarwinDesktopNotificationUsesArgv(t *testing.T) {
	title := `apx "alert"\test` + "\r\nsecond"
	body := `quota 90% "hit" \ do shell script "id"` + "\nline2"
	args := desktopNotificationArgs("darwin", title, body)
	if len(args) != 5 {
		t.Fatalf("got %d args, want 5: %q", len(args), args)
	}
	if args[0] != "osascript" || args[1] != "-e" {
		t.Fatalf("unexpected command prefix: %q", args[:2])
	}
	if !strings.Contains(args[2], "on run argv") || strings.Contains(args[2], "do shell script") || strings.Contains(args[2], title) || strings.Contains(args[2], body) {
		t.Fatalf("script must pass title/body via argv without interpolation: %q", args[2])
	}
	if args[3] != body || args[4] != title {
		t.Fatalf("unexpected argv values: body=%q title=%q", args[3], args[4])
	}
}
