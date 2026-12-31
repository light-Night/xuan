package tools

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type zipFile struct{ name, body string }

func zipBytes(t *testing.T, files ...zipFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// pdfBytes builds a minimal PDF whose content stream is Flate-encoded.
func pdfBytes(t *testing.T, content string) []byte {
	t.Helper()
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	if _, err := zw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	fmt.Fprintf(&b, "1 0 obj << /Length %d >>\nstream\n", comp.Len())
	b.Write(comp.Bytes())
	b.WriteString("\nendstream\nendobj\ntrailer\n%%EOF\n")
	return b.Bytes()
}

func TestDocumentExtractsTextFromLocalFormats(t *testing.T) {
	cfg := fileConfig(t)
	dir := filepath.Join(cfg.Roots["notes"], "资料")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "说明.txt"), "纯文本内容\n")
	write(t, filepath.Join(dir, "报告.docx"), string(zipBytes(t, zipFile{
		"word/document.xml",
		`<w:document xmlns:w="x"><w:body><w:p><w:r><w:t>第一段</w:t></w:r></w:p><w:p><w:r><w:t>Hello</w:t></w:r></w:p></w:body></w:document>`,
	})))
	write(t, filepath.Join(dir, "表格.xlsx"), string(zipBytes(t,
		zipFile{"xl/sharedStrings.xml", `<sst><si><t>姓名</t></si><si><t>张三</t></si></sst>`},
		zipFile{"xl/worksheets/sheet1.xml", `<worksheet><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row><row r="2"><c r="A2"><v>42</v></c></row></sheetData></worksheet>`},
	)))
	write(t, filepath.Join(dir, "幻灯片.pptx"), string(zipBytes(t, zipFile{
		"ppt/slides/slide1.xml",
		`<p:sld><p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>幻灯片标题</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:sld>`,
	})))
	write(t, filepath.Join(dir, "手册.pdf"), string(pdfBytes(t, "BT /F1 12 Tf 72 720 Td (Hello PDF) Tj ET")))

	e := engine(t, cfg)
	s := bindProject(t, e, "notes", "资料")
	want := map[string]string{
		"说明.txt":   "纯文本内容",
		"报告.docx":  "第一段",
		"表格.xlsx":  "姓名\t张三",
		"幻灯片.pptx": "幻灯片标题",
		"手册.pdf":   "Hello PDF",
	}
	for path, fragment := range want {
		got, err := e.Execute(t.Context(), s, Call{Kind: Document, Root: "notes", Path: path}, nil)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if !got.Untrusted || !strings.Contains(got.Text, fragment) {
			t.Fatalf("%s => %q", path, got.Text)
		}
	}
}

func TestDocumentRejectsUnreadableOrUnscoped(t *testing.T) {
	cfg := fileConfig(t)
	dir := filepath.Join(cfg.Roots["notes"], "资料")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "说明.txt"), "纯文本内容\n")
	if err := os.WriteFile(filepath.Join(dir, "raw.bin"), []byte{0xff, 0xfe, 0x00}, 0600); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "broken.docx"), "not a zip container")

	e := engine(t, cfg)
	s := bindProject(t, e, "notes", "资料")
	for _, path := range []string{"raw.bin", "broken.docx"} {
		if _, err := e.Execute(t.Context(), s, Call{Kind: Document, Root: "notes", Path: path}, nil); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s => %v, want ErrInvalid", path, err)
		}
	}

	for _, restrict := range []func(*Scope){
		func(s *Scope) { s.Task.Read = false },
		func(s *Scope) { s.Device.Read = false },
		func(s *Scope) { s.Task.Roots = nil },
		func(s *Scope) { s.Authorized = func() bool { return false } },
	} {
		limited := s
		restrict(&limited)
		if _, err := e.Execute(t.Context(), limited, Call{Kind: Document, Root: "notes", Path: "说明.txt"}, nil); !errors.Is(err, ErrDenied) {
			t.Errorf("unscoped document allowed: %v", err)
		}
	}
	if _, err := e.Execute(t.Context(), s, Call{Kind: Document, Root: "other", Path: "说明.txt"}, nil); !errors.Is(err, ErrDenied) {
		t.Fatal("document across roots was allowed")
	}

	// Without a pinned project, an authorized root works directly.
	got, err := e.Execute(t.Context(), scope(), Call{Kind: Document, Root: "notes", Path: "资料/说明.txt"}, nil)
	if err != nil || !strings.Contains(got.Text, "纯文本内容") {
		t.Fatalf("root-mode document => %q, %v", got.Text, err)
	}
}
