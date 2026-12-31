package tools

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"compress/zlib"
	"context"
	"encoding/xml"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"
)

// maxDocumentBytes bounds every inflated/decoded stream so a crafted document
// cannot expand without limit while it is parsed in memory.
const maxDocumentBytes = 8 << 20

func readBytes(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, ErrFailed
	}
	if int64(len(b)) > limit {
		return nil, ErrLimit
	}
	return b, nil
}

func clampText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n...[content truncated at the size limit]"
}

// document reads one local file and extracts its text. It never uses the
// network or an external process: Office Open XML is unzipped and parsed with
// the standard library, PDF text is extracted best-effort, and anything else
// is returned as plain text. The whole file is bounded by the size limit.
func (e *Engine) document(ctx context.Context, s Scope, c Call, before snapshot) (Result, error) {
	dir, err := e.parent(s, c)
	if err != nil {
		return Result{}, err
	}
	defer dir.Close()
	f, err := dir.OpenFile(path.Base(c.Path), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Result{}, ErrPath
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return Result{}, ErrPath
	}
	if !e.cfg.PreapproveReads && !sameFile(before.info, info) {
		return Result{}, ErrChanged
	}
	data, err := readBytes(f, e.cfg.MaxBytes)
	if err != nil {
		return Result{}, err
	}
	text, err := extractText(c.Path, data)
	if err != nil {
		return Result{}, err
	}
	if err := s.check(ctx); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(text) == "" {
		return Result{}, ErrInvalid
	}
	return Result{Text: clampText(text, int(e.cfg.MaxBytes)), Untrusted: true}, nil
}

func extractText(name string, data []byte) (string, error) {
	switch {
	case bytes.HasPrefix(data, []byte("%PDF-")):
		return pdfText(data), nil
	case bytes.HasPrefix(data, []byte("PK\x03\x04")), bytes.HasPrefix(data, []byte("PK\x05\x06")):
		return officeText(name, data)
	}
	// A document extension that does not carry its container signature is
	// corrupt; never fall back to dumping its raw bytes as text.
	switch strings.ToLower(path.Ext(name)) {
	case ".pdf", ".docx", ".xlsx", ".pptx":
		return "", ErrInvalid
	}
	if !validText(string(data)) {
		return "", ErrInvalid
	}
	return string(data), nil
}

// officeText extracts text from a ZIP-container Office document. Only the
// Open XML formats (.docx/.xlsx/.pptx) are recognized.
func officeText(name string, data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", ErrInvalid
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".xlsx":
		return xlsxText(zr)
	case ".docx", ".pptx":
		parts := xmlParts(zr, strings.ToLower(path.Ext(name)))
		var out strings.Builder
		for _, part := range parts {
			b, err := readZip(zr, part)
			if err != nil {
				continue
			}
			out.WriteString(xmlText(b))
			out.WriteByte('\n')
		}
		if strings.TrimSpace(out.String()) == "" {
			return "", ErrInvalid
		}
		return out.String(), nil
	}
	return "", ErrInvalid
}

func xmlParts(zr *zip.Reader, ext string) []string {
	if ext == ".docx" {
		return []string{"word/document.xml"}
	}
	var names []string
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "ppt/slides/slide") && strings.HasSuffix(f.Name, ".xml") {
			names = append(names, f.Name)
		}
	}
	slices.Sort(names)
	return names
}

func readZip(zr *zip.Reader, name string) ([]byte, error) {
	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, ErrFailed
		}
		defer rc.Close()
		return readBytes(rc, maxDocumentBytes)
	}
	return nil, ErrInvalid
}

// xmlText walks the XML and keeps character data, inserting line breaks at
// paragraph and row boundaries so the layout survives tag removal.
func xmlText(data []byte) string {
	var out strings.Builder
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.CharData:
			out.Write(t)
		case xml.StartElement:
			switch t.Name.Local {
			case "br", "cr":
				out.WriteByte('\n')
			case "tab":
				out.WriteByte('\t')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "p", "tr":
				out.WriteByte('\n')
			}
		}
	}
	return out.String()
}

// xlsxText resolves shared strings and renders each worksheet as tab-separated
// rows. Cells of type "s" index into xl/sharedStrings.xml.
func xlsxText(zr *zip.Reader) (string, error) {
	shared, _ := sharedStrings(zr)
	var names []string
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "xl/worksheets/sheet") && strings.HasSuffix(f.Name, ".xml") {
			names = append(names, f.Name)
		}
	}
	if len(names) == 0 {
		return "", ErrInvalid
	}
	slices.Sort(names)
	var out strings.Builder
	for _, name := range names {
		b, err := readZip(zr, name)
		if err != nil {
			continue
		}
		out.WriteString(sheetText(b, shared))
		out.WriteByte('\n')
	}
	if strings.TrimSpace(out.String()) == "" {
		return "", ErrInvalid
	}
	return out.String(), nil
}

func sharedStrings(zr *zip.Reader) ([]string, error) {
	b, err := readZip(zr, "xl/sharedStrings.xml")
	if err != nil {
		return nil, err
	}
	var list []string
	var cur strings.Builder
	inSI := false
	dec := xml.NewDecoder(bytes.NewReader(b))
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "si" {
				cur.Reset()
				inSI = true
			}
		case xml.EndElement:
			if t.Name.Local == "si" && inSI {
				list = append(list, cur.String())
				inSI = false
			}
		case xml.CharData:
			if inSI {
				cur.Write(t)
			}
		}
	}
	return list, nil
}

func sheetText(data []byte, shared []string) string {
	var out strings.Builder
	var cells []string
	var buf strings.Builder
	inValue, isShared := false, false
	flush := func() {
		v := buf.String()
		if isShared {
			if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && i >= 0 && i < len(shared) {
				v = shared[i]
			}
		}
		cells = append(cells, v)
		buf.Reset()
		isShared = false
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				cells = cells[:0]
			case "c":
				for _, a := range t.Attr {
					if a.Name.Local == "t" && a.Value == "s" {
						isShared = true
					}
				}
			case "v", "t":
				inValue = true
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v", "t":
				inValue = false
			case "c":
				flush()
			case "row":
				out.WriteString(strings.Join(cells, "\t"))
				out.WriteByte('\n')
			}
		case xml.CharData:
			if inValue {
				buf.Write(t)
			}
		}
	}
	return out.String()
}

// pdfText is a best-effort extractor: it inflates every stream and keeps the
// text-showing operators. It works for simple text PDFs and returns nothing
// useful for scanned images or exotic CID-encoded fonts.
func pdfText(data []byte) string {
	var out strings.Builder
	for _, stream := range pdfStreams(data) {
		writePDFText(stream, &out)
		if out.Len() > maxDocumentBytes {
			break
		}
	}
	return strings.TrimSpace(out.String())
}

func pdfStreams(data []byte) [][]byte {
	var out [][]byte
	offset := 0
	for {
		i := bytes.Index(data[offset:], []byte("stream"))
		if i < 0 {
			break
		}
		i += offset
		if i >= 3 && string(data[i-3:i]) == "end" {
			offset = i + len("stream")
			continue
		}
		j := i + len("stream")
		if j >= len(data) || (data[j] != '\r' && data[j] != '\n') {
			offset = j
			continue
		}
		if data[j] == '\r' {
			j++
		}
		if j < len(data) && data[j] == '\n' {
			j++
		}
		end := bytes.Index(data[j:], []byte("endstream"))
		if end < 0 {
			end = len(data) - j
		}
		out = append(out, inflate(data[j:j+end]))
		offset = j + end + len("endstream")
	}
	return out
}

func inflate(raw []byte) []byte {
	readers := []func(io.Reader) (io.ReadCloser, error){
		zlib.NewReader,
		func(r io.Reader) (io.ReadCloser, error) { return flate.NewReader(r), nil },
	}
	for _, open := range readers {
		zr, err := open(bytes.NewReader(raw))
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(zr, maxDocumentBytes))
		zr.Close()
		if err == nil && len(b) > 0 {
			return b
		}
	}
	return raw
}

// writePDFText walks a content stream and appends the literal and hex strings
// it finds, adding a line break after each text block.
func writePDFText(data []byte, out *strings.Builder) {
	for i := 0; i < len(data); {
		switch data[i] {
		case '(':
			s, n := pdfLiteral(data[i:])
			out.WriteString(s)
			i += n
		case '<':
			if i+1 < len(data) && data[i+1] == '<' {
				i += 2
				continue
			}
			s, n := pdfHex(data[i:])
			out.WriteString(s)
			i += n
		case 'E':
			if bytes.HasPrefix(data[i:], []byte("ET")) {
				out.WriteByte('\n')
				i += 2
				continue
			}
			i++
		default:
			i++
		}
	}
}

// pdfLiteral decodes a balanced ( ... ) string, including escapes.
func pdfLiteral(b []byte) (string, int) {
	var sb strings.Builder
	i, depth := 1, 1
	for i < len(b) {
		c := b[i]
		switch c {
		case '\\':
			i++
			if i >= len(b) {
				break
			}
			switch d := b[i]; {
			case d == 'n':
				sb.WriteByte('\n')
			case d == 'r':
				sb.WriteByte('\r')
			case d == 't':
				sb.WriteByte('\t')
			case d == 'b':
				sb.WriteByte('\b')
			case d == 'f':
				sb.WriteByte('\f')
			case d == '\n' || d == '\r':
				// Line continuation: nothing to emit.
			case d >= '0' && d <= '7':
				v := 0
				for n := 0; n < 3 && i < len(b) && b[i] >= '0' && b[i] <= '7'; n++ {
					v = v*8 + int(b[i]-'0')
					i++
				}
				sb.WriteByte(byte(v))
				continue
			default:
				sb.WriteByte(d)
			}
			i++
		case '(':
			depth++
			sb.WriteByte(c)
			i++
		case ')':
			depth--
			if depth == 0 {
				return sb.String(), i + 1
			}
			sb.WriteByte(c)
			i++
		default:
			sb.WriteByte(c)
			i++
		}
	}
	return sb.String(), i
}

func pdfHex(b []byte) (string, int) {
	var digits []byte
	i := 1
	for i < len(b) && b[i] != '>' {
		if c := b[i]; c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' {
			digits = append(digits, c)
		}
		i++
	}
	if i < len(b) {
		i++
	}
	if len(digits)%2 == 1 {
		digits = append(digits, '0')
	}
	out := make([]byte, len(digits)/2)
	for j := range out {
		out[j] = hexVal(digits[2*j])<<4 | hexVal(digits[2*j+1])
	}
	return string(out), i
}

func hexVal(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}
