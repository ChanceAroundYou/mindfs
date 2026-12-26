package kanban

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectMediaDocuments(t *testing.T) {
	ctx := t.Context()
	var buf bytes.Buffer
	wr := zip.NewWriter(&buf)
	file, err := wr.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(file, `<doc xmlns:w="word"><w:p><w:r><w:t>测试 &amp; evidence</w:t></w:r></w:p></doc>`)
	if err = wr.Close(); err != nil {
		t.Fatal(err)
	}
	result, err := projectDocument(ctx, buf.Bytes(), "test.docx", 0)
	if err != nil || !strings.Contains(result, "测试") || !strings.Contains(result, "evidence") {
		t.Fatal(result, err)
	}
	for _, path := range []string{"file.docx", "file.pdf", "file.txt", "file.png"} {
		if _, err := projectDocument(ctx, []byte{0, 255}, path, 0); err == nil {
			t.Fatal(path)
		}
	}
	result, err = projectDocument(ctx, []byte(strings.Repeat("你", 4000)+"好"), "report.md", 0)
	if err != nil || !strings.Contains(result, `"next_offset":4000`) {
		t.Fatal(err)
	}
	result, err = projectDocument(ctx, []byte(strings.Repeat("你", 4000)+"好"), "report.md", 4000)
	if err != nil || !strings.Contains(result, `"text":"好"`) {
		t.Fatal(result, err)
	}
	if _, err = exec.LookPath("pdftotext"); err != nil {
		t.Skip("no pdftotext")
	}
	// Minimal, local one-page document with an actual text layer.
	stream := "BT /F1 12 Tf 10 30 Td (paper evidence) Tj ET"
	objects := []string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 80] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>", "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>", fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream)}
	pdf := "%PDF-1.4\n"
	table := "xref\n0 6\n0000000000 65535 f \n"
	for i, o := range objects {
		table += fmt.Sprintf("%010d 00000 n \n", len(pdf))
		pdf += fmt.Sprintf("%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	pdf += table + fmt.Sprintf("trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(pdf))
	result, err = projectDocument(ctx, []byte(pdf), "report.pdf", 0)
	if err != nil || !strings.Contains(result, "paper evidence") {
		t.Fatal(result, err)
	}
}

func TestProjectImageBoundary(t *testing.T) {
	dir := t.TempDir()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 75, 60))); err != nil {
		t.Fatal(err)
	}
	imageData, err := projectImage(append(b.Bytes(), []byte("must-not-forward")...))
	if err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(imageData, "data:image/jpeg;base64,"))
	if err != nil || bytes.Contains(data, []byte("must-not-forward")) {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 75 || cfg.Height != 60 {
		t.Fatal(cfg, err)
	}
	if _, err = projectImage([]byte("https://example.invalid")); err == nil {
		t.Fatal("non-image accepted")
	}
	path := filepath.Join(dir, "proof.png")
	if err = os.WriteFile(path, b.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = readProjectMedia(dir, "proof.png"); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(path, filepath.Join(dir, "alias.png")); err == nil {
		if _, err = readProjectMedia(dir, "alias.png"); err == nil {
			t.Fatal("link accepted")
		}
	}
	for _, file := range []string{"../proof.png", path, ".mindfs/db", "secret.png"} {
		if _, err = readProjectMedia(dir, file); err == nil {
			t.Fatal("accepted", file)
		}
	}
}

func TestProjectAttachmentLegacyReferences(t *testing.T) {
	f := newLCDialogActionFixture(t, "proj_old_media", nil)
	path, err := f.store.root.MetaFileAbsolutePath("upload/2026-12-27/旧图.png")
	if err != nil {
		t.Fatal(err)
	}
	rows := workspaceUploads(f.store.root, "[file: "+path+"]\n[file: /other/upload/2026-12-27/other.png]")
	raw, _ := json.Marshal(rows)
	if len(rows) != 1 || rows[0].Kind != "image" || strings.Contains(string(raw), f.store.root.RootPath) {
		t.Fatalf("unexpected paths %s", raw)
	}
}
