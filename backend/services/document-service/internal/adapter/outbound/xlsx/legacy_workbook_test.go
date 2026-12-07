package xlsx

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"order-fill/backend/services/document-service/internal/domain/spreadsheet"
)

func TestLoadLegacyReadsCachedValuesAndConvertsToMutableWorkbook(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("testdata", "libreoffice-features.xls"))
	if err != nil {
		t.Fatal(err)
	}
	loader, ok := NewCodec().(interface {
		LoadLegacy([]byte) (spreadsheet.Workbook, error)
	})
	if !ok {
		t.Fatal("codec does not expose optional legacy XLS loading")
	}
	book, err := loader.LoadLegacy(content)
	if err != nil {
		t.Fatalf("LoadLegacy: %v", err)
	}
	sheets := book.Sheets()
	if len(sheets) != 2 {
		t.Fatalf("sheet count = %d, want 2", len(sheets))
	}
	first := sheets[0]
	for _, test := range []struct {
		row, column int
		want        string
	}{
		{row: 1, column: 1, want: "Text"},
		{row: 1, column: 2, want: "123.5"},
		{row: 1, column: 3, want: "2020-01-01"},
		{row: 1, column: 7, want: "247"}, // cached formula result, not recalculated
		{row: 1, column: 10, want: "1"},  // OOXML boolean true
		{row: 5, column: 1, want: "Café ünï"},
	} {
		if got := first.Value(test.row, test.column); got != test.want {
			t.Errorf("cell (%d,%d) = %q, want %q", test.row, test.column, got, test.want)
		}
	}
	if got := sheets[1].Name(); got != "Second" {
		t.Fatalf("second sheet = %q, want Second", got)
	}
	styled, ok := first.(spreadsheet.Styled)
	if !ok {
		t.Fatal("converted sheet does not expose standard workbook style metadata")
	}
	if merges := styled.Merges(); len(merges) != 1 || merges[0] != (spreadsheet.Merge{Row: 2, Column: 1, Height: 2, Width: 3}) {
		t.Fatalf("converted merged cells = %#v", merges)
	}
	if formulas, ok := first.(spreadsheet.Formulated); ok && len(formulas.Formulas()) != 0 {
		t.Fatalf("converted workbook unexpectedly retained formulas: %#v", formulas.Formulas())
	}
	saved, err := book.Save()
	if err != nil {
		t.Fatalf("save converted workbook: %v", err)
	}
	sheetXML := legacyTestZipEntry(t, saved, "xl/worksheets/sheet1.xml")
	for _, want := range []string{
		`<c r="A1" t="inlineStr">`,
		`<c r="B1"><v>123.5</v></c>`,
		`<c r="C1" t="inlineStr">`, // date remains its rendered common date text
		`<c r="E1"><v>1</v></c>`,
		`<c r="J1" t="b"><v>1</v></c>`,
	} {
		if !strings.Contains(sheetXML, want) {
			t.Errorf("converted worksheet XML lacks %q", want)
		}
	}
	first.SetNumber(1, 2, 99)
	saved, err = book.Save()
	if err != nil {
		t.Fatalf("save converted workbook: %v", err)
	}
	reloaded, err := NewCodec().Load(saved)
	if err != nil {
		t.Fatalf("reload converted workbook: %v", err)
	}
	reloadedFirst, _ := reloaded.Sheet(first.Name())
	if got := reloadedFirst.Value(1, 2); got != "99" {
		t.Fatalf("saved updated value = %q, want 99", got)
	}
}

func legacyTestZipEntry(t *testing.T, content []byte, name string) string {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range archive.File {
		if file.Name != name {
			continue
		}
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, readErr := io.ReadAll(reader)
		closeErr := reader.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		return string(data)
	}
	t.Fatalf("zip entry %q is missing", name)
	return ""
}

func TestLoadLegacyRejectsEmptyAndMalformedContent(t *testing.T) {
	loader := NewCodec().(interface {
		LoadLegacy([]byte) (spreadsheet.Workbook, error)
	})
	for _, content := range [][]byte{nil, {}, []byte("not a BIFF workbook")} {
		if _, err := loader.LoadLegacy(content); err == nil {
			t.Errorf("LoadLegacy(%q) unexpectedly succeeded", content)
		}
	}
}
