package tui

import (
	"bytes"
	"testing"
)

func TestLoginURLWriterOpensTheWholeLinkOnce(t *testing.T) {
	const link = "https://accounts.google.com/o/oauth2/auth?access_type=offline&client_id=x&prompt=consent&redirect_uri=y&response_type=code&scope=z"
	var out bytes.Buffer
	var opened []string
	w := &loginURLWriter{out: &out, open: func(u string) error { opened = append(opened, u); return nil }}

	text := "Open this link in a browser to log in with Google:\n\n  " + link + "\n\nThen paste the code:\n" + link + "\n"
	for i := 0; i < len(text); i += 7 { // split mid-line, as a pipe does
		end := min(i+7, len(text))
		if _, err := w.Write([]byte(text[i:end])); err != nil {
			t.Fatal(err)
		}
	}
	if out.String() != text {
		t.Errorf("output was changed:\n%q", out.String())
	}
	if len(opened) != 1 || opened[0] != link {
		t.Errorf("opened %q, want the whole link once", opened)
	}
}
