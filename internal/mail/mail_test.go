package mail

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/MJAZ93/Golytics/internal/triage"
)

func TestBuildWithAttachment(t *testing.T) {
	m := triage.Mail{Kind: "urgent", Subject: "panic em x", Text: "texto", HTML: "<p>html</p>", At: time.Now(),
		Files: []triage.File{{Name: "golytics-mavonela-20261128-1200.md", Type: "text/markdown", Body: []byte("# título\n```text\nstack\n```\n")}}}
	msg, err := mail.ReadMessage(bytes.NewReader(Build("a@b.co", []string{"c@d.co"}, m)))
	if err != nil {
		t.Fatal(err)
	}
	mt, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if mt != "multipart/mixed" {
		t.Fatalf("content type %s", mt)
	}
	r := multipart.NewReader(msg.Body, params["boundary"])
	alt, err := r.NextPart()
	if err != nil || !strings.HasPrefix(alt.Header.Get("Content-Type"), "multipart/alternative") {
		t.Fatalf("first part: %v %v", err, alt.Header)
	}
	att, err := r.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if att.FileName() != "golytics-mavonela-20261128-1200.md" {
		t.Fatalf("filename %q", att.FileName())
	}
	body, _ := io.ReadAll(att) // multipart decodes quoted-printable only; base64 stays encoded
	if len(body) == 0 {
		t.Fatal("empty attachment")
	}
	if _, err := r.NextPart(); err != io.EOF {
		t.Fatalf("expected the end, got %v", err)
	}
}

func TestBuildWithoutAttachmentIsAlternative(t *testing.T) {
	msg, _ := mail.ReadMessage(bytes.NewReader(Build("a@b.co", []string{"c@d.co"}, triage.Mail{Subject: "s", Text: "t", HTML: "h"})))
	if mt, _, _ := mime.ParseMediaType(msg.Header.Get("Content-Type")); mt != "multipart/alternative" {
		t.Fatalf("content type %s", mt)
	}
}
