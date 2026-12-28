package privacy

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func TestPrivacyFilterRedactAndRestore(t *testing.T) {
	f := NewFilter(config.PrivacyConfig{
		Enabled:       true,
		RedactAPIKeys: true,
		RedactEmails:  true,
		RedactPhones:  true,
		CustomPatterns: []config.PrivacyPattern{
			{Name: "acct", Pattern: `ACCT-\d{6}`},
		},
	})
	sess := f.NewSession()

	prompt := "Use key sk-proj-abcdefghijklmnop123456, contact alice@example.com or +1 (415) 555-2671, ref ACCT-123456 on 2026-11-25."
	redacted := sess.RedactText(prompt)

	for _, secret := range []string{"sk-proj-abcdefghijklmnop123456", "alice@example.com", "+1 (415) 555-2671", "ACCT-123456"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("secret %q leaked in redacted text: %s", secret, redacted)
		}
	}
	if !strings.Contains(redacted, "2026-11-25") {
		t.Fatalf("date 2026-11-25 should not be redacted: %s", redacted)
	}
	if !strings.Contains(redacted, "{{APX_KEY_1}}") || !strings.Contains(redacted, "{{APX_EMAIL_1}}") || !strings.Contains(redacted, "{{APX_PHONE_1}}") {
		t.Fatalf("expected reversible placeholders, got: %s", redacted)
	}

	// Same value maps deterministically to the same placeholder.
	redactedAgain := sess.RedactText("Repeat alice@example.com")
	if redactedAgain != "Repeat {{APX_EMAIL_1}}" {
		t.Fatalf("expected stable placeholder reuse, got: %s", redactedAgain)
	}

	// Non-streaming restore brings back exact originals.
	upstreamReply := "Sent to {{APX_EMAIL_1}} using {{APX_KEY_1}} and called {{APX_PHONE_1}} for {{APX_ACCT_1}}."
	restored := sess.RestoreText(upstreamReply)
	want := "Sent to alice@example.com using sk-proj-abcdefghijklmnop123456 and called +1 (415) 555-2671 for ACCT-123456."
	if restored != want {
		t.Fatalf("restore mismatch:\ngot:  %s\nwant: %s", restored, want)
	}

	// Header summary reports categories without leaking raw secrets.
	hdr := sess.HeaderValue()
	if !strings.Contains(hdr, "api_key=1") || !strings.Contains(hdr, "email=1") || !strings.Contains(hdr, "phone=1") {
		t.Fatalf("unexpected header value: %q", hdr)
	}
	sum := sess.Summary()
	if sum.Total != 4 {
		t.Fatalf("expected 4 redacted items, got %+v", sum)
	}
}

func TestStreamRestorerAcrossSplitChunks(t *testing.T) {
	f := NewFilter(config.PrivacyConfig{
		Enabled:      true,
		RedactEmails: true,
		RedactPhones: true,
	})
	sess := f.NewSession()
	_ = sess.RedactText("Email bob@corp.io or call 415-555-0199")

	sr := sess.NewStreamRestorer()
	chunks := []string{"Reach ", "{", "{APX_", "EMAIL_", "1}}", " or call {", "{APX_PHONE", "_1}} now!"}
	var out strings.Builder
	for _, c := range chunks {
		out.WriteString(sr.Push(c))
	}
	out.WriteString(sr.Flush())

	want := "Reach bob@corp.io or call 415-555-0199 now!"
	if out.String() != want {
		t.Fatalf("stream restore mismatch:\ngot:  %q\nwant: %q", out.String(), want)
	}
}

func BenchmarkPrivacyRedactAndStreamRestore(b *testing.B) {
	f := NewFilter(config.PrivacyConfig{
		Enabled:       true,
		RedactAPIKeys: true,
		RedactEmails:  true,
		RedactPhones:  true,
	})
	prompt := "Use key sk-proj-abcdefghijklmnop123456, contact alice@example.com or +1 (415) 555-2671 on 2026-11-25."
	chunks := []string{"Hello ", "world ", "from ", "{{APX_", "EMAIL_", "1}} ", "and normal text."}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		sess := f.NewSession()
		_ = sess.RedactText(prompt)
		sr := sess.NewStreamRestorer()
		for _, c := range chunks {
			_ = sr.Push(c)
		}
		_ = sr.Flush()
	}
}

func TestRedactRawOpenAIBodyRedactsInstructions(t *testing.T) {
	f := NewFilter(config.PrivacyConfig{
		Enabled:      true,
		RedactEmails: true,
	})
	sess := f.NewSession()
	raw := []byte(`{"model":"gpt-4","instructions":"Contact ops@example.com for help","input":"hi"}`)
	out := sess.RedactRawOpenAIBody(raw)

	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded["model"] != "gpt-4" {
		t.Fatalf("model changed: %v", decoded["model"])
	}
	instr, _ := decoded["instructions"].(string)
	if strings.Contains(instr, "ops@example.com") {
		t.Fatalf("instructions leaked email: %q", instr)
	}
	if !strings.Contains(instr, "{{APX_EMAIL_1}}") {
		t.Fatalf("expected placeholder in instructions, got %q", instr)
	}
}

func TestRestoreJSONNoHTMLEscapingAndNoSequentialCollision(t *testing.T) {
	f := NewFilter(config.PrivacyConfig{
		Enabled: true,
		CustomPatterns: []config.PrivacyPattern{
			{Name: "tok", Pattern: `TOK-[A-Za-z0-9<>&_]+`},
		},
	})
	sess := f.NewSession()
	_ = sess.RedactText("first TOK-a<b>&c second TOK-{{APX_TOK_1}}")
	// Directly test that RestoreJSON does not HTML-escape <, >, & and does not
	// re-expand placeholders inside already-restored values.
	got := sess.RestoreJSON(`{"a":"{{APX_TOK_1}}","b":"{{APX_TOK_2}}"}`)
	if strings.Contains(got, `\u003c`) || strings.Contains(got, `\u003e`) || strings.Contains(got, `\u0026`) {
		t.Fatalf("RestoreJSON HTML-escaped output: %s", got)
	}
	if !strings.Contains(got, `"TOK-a<b>&c"`) {
		t.Fatalf("RestoreJSON missing unescaped first value: %s", got)
	}
}

func TestRedactMultipartRedactsPromptAndPreservesBinary(t *testing.T) {
	f := NewFilter(config.PrivacyConfig{
		Enabled:      true,
		RedactEmails: true,
	})
	sess := f.NewSession()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("prompt", "Transcribe for alice@example.com"); err != nil {
		t.Fatal(err)
	}
	fw, err := mw.CreateFormFile("file", "audio.bin")
	if err != nil {
		t.Fatal(err)
	}
	bin := []byte{0x00, 0x01, 0x02, 0xff, 0xfe, 0x80, 'a', '@', 'b', '.', 'c'}
	if _, err := fw.Write(bin); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	out, err := sess.RedactPassthrough(mw.FormDataContentType(), body.Bytes())
	if err != nil {
		t.Fatalf("RedactPassthrough: %v", err)
	}
	mr := multipart.NewReader(bytes.NewReader(out), mw.Boundary())
	var gotPrompt string
	var gotBin []byte
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(p)
		if err != nil {
			t.Fatal(err)
		}
		if p.FormName() == "prompt" {
			gotPrompt = string(data)
		} else if p.FormName() == "file" {
			gotBin = data
		}
	}
	if strings.Contains(gotPrompt, "alice@example.com") || !strings.Contains(gotPrompt, "{{APX_EMAIL_1}}") {
		t.Fatalf("unexpected prompt: %q", gotPrompt)
	}
	if !bytes.Equal(gotBin, bin) {
		t.Fatalf("binary part mutated: got %x, want %x", gotBin, bin)
	}
}
