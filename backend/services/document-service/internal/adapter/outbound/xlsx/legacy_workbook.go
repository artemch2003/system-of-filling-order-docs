package xlsx

import (
	"archive/zip"
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/kardianos/xls"

	"order-fill/backend/services/document-service/internal/domain/spreadsheet"
)

const (
	legacyWorkbookContentType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"
	legacySheetContentType    = "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"
)

// LoadLegacy reads a BIFF .xls workbook and converts its cell values into the
// application's mutable OOXML workbook. Formula cells contribute their last
// cached value; formulas, macros, and legacy presentation metadata are not run
// or carried into the converted workbook.
func (codec) LoadLegacy(content []byte) (spreadsheet.Workbook, error) {
	if len(content) == 0 {
		return nil, fmt.Errorf("xlsx: legacy XLS workbook is empty")
	}
	parsed, err := xls.OpenReader(bytes.NewReader(content), "")
	if err != nil {
		return nil, fmt.Errorf("xlsx: parse legacy XLS: %w", err)
	}
	parts := make([]legacySheetPart, 0, parsed.NumSheets())
	names := make(map[string]struct{}, parsed.NumSheets())
	for index := 0; index < parsed.NumSheets(); index++ {
		sheet, err := parsed.GetSheet(index)
		if err != nil {
			return nil, fmt.Errorf("xlsx: parse legacy XLS sheet %d: %w", index, err)
		}
		if sheet.Type != xls.SheetWorksheet {
			continue
		}
		name := sheet.Name
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("xlsx: legacy XLS sheet %d has no name", index)
		}
		nameKey := strings.ToLower(name)
		if _, exists := names[nameKey]; exists {
			return nil, fmt.Errorf("xlsx: legacy XLS has duplicate sheet name %q", name)
		}
		names[nameKey] = struct{}{}
		parts = append(parts, legacySheetPart{name: name, visibility: sheet.Visibility, data: writeLegacySheet(sheet)})
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("xlsx: legacy XLS has no worksheets")
	}
	contentBytes, err := writeLegacyWorkbook(parts)
	if err != nil {
		return nil, fmt.Errorf("xlsx: convert legacy XLS: %w", err)
	}
	book, err := NewCodec().Load(contentBytes)
	if err != nil {
		return nil, fmt.Errorf("xlsx: load converted legacy XLS: %w", err)
	}
	return book, nil
}

type legacySheetPart struct {
	name       string
	visibility xls.TWorkSheetVisibility
	data       []byte
}

func writeLegacySheet(source *xls.WorkSheet) []byte {
	var output bytes.Buffer
	output.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for _, row := range source.Rows() {
		rowNumber := row.Index() + 1
		if rowNumber < 1 {
			continue
		}
		output.WriteString(`<row r="`)
		output.WriteString(strconv.Itoa(rowNumber))
		output.WriteString(`">`)
		for _, column := range row.Cols() {
			writeLegacyCell(&output, row, column, rowNumber)
		}
		output.WriteString(`</row>`)
	}
	output.WriteString(`</sheetData>`)
	merges := source.MergedCells()
	if len(merges) > 0 {
		output.WriteString(`<mergeCells count="`)
		output.WriteString(strconv.Itoa(len(merges)))
		output.WriteString(`">`)
		for _, merge := range merges {
			first := spreadsheet.ColumnName(merge.FirstCol+1) + fmt.Sprint(merge.FirstRow+1)
			last := spreadsheet.ColumnName(merge.LastCol+1) + fmt.Sprint(merge.LastRow+1)
			output.WriteString(`<mergeCell ref="`)
			output.WriteString(first)
			output.WriteString(`:`)
			output.WriteString(last)
			output.WriteString(`"/>`)
		}
		output.WriteString(`</mergeCells>`)
	}
	output.WriteString(`</worksheet>`)
	return output.Bytes()
}

func writeLegacyCell(output *bytes.Buffer, row *xls.Row, column, rowNumber int) {
	cell := row.Value(column)
	text := row.ColExact(column)
	if text == "" {
		return
	}
	cellRef := spreadsheet.ColumnName(column+1) + strconv.Itoa(rowNumber)
	switch cell.Kind {
	case xls.KindNumber:
		if math.IsNaN(cell.Float) || math.IsInf(cell.Float, 0) {
			writeLegacyInlineString(output, cellRef, text)
			return
		}
		// BIFF product codes sometimes use a zero-padded numeric format.
		// Keep their spelling, while ordinary numeric cells stay numeric.
		if cell.Int >= 0 && float64(cell.Int) == cell.Float && len(cell.Format) > len(text) && len(cell.Format) <= 32 && strings.Trim(cell.Format, "0") == "" {
			writeLegacyInlineString(output, cellRef, strings.Repeat("0", len(cell.Format)-len(text))+text)
			return
		}
		output.WriteString(`<c r="`)
		output.WriteString(cellRef)
		output.WriteString(`"><v>`)
		output.WriteString(strconv.FormatFloat(cell.Float, 'f', -1, 64))
		output.WriteString(`</v></c>`)
	case xls.KindBool:
		output.WriteString(`<c r="`)
		output.WriteString(cellRef)
		output.WriteString(`" t="b"><v>`)
		if cell.Bool {
			output.WriteString("1")
		} else {
			output.WriteString("0")
		}
		output.WriteString(`</v></c>`)
	default:
		// Keep strings and rendered dates as text; formula results are read as
		// their cached cell kind and are never recalculated or serialized as formulas.
		writeLegacyInlineString(output, cellRef, text)
	}
}

func writeLegacyInlineString(output *bytes.Buffer, cellRef, value string) {
	output.WriteString(`<c r="`)
	output.WriteString(cellRef)
	output.WriteString(`" t="inlineStr"><is><t xml:space="preserve">`)
	output.WriteString(escapeXML(value))
	output.WriteString(`</t></is></c>`)
}

func writeLegacyWorkbook(sheets []legacySheetPart) ([]byte, error) {
	var content bytes.Buffer
	archive := zip.NewWriter(&content)
	parts := []struct {
		name string
		data []byte
	}{
		{name: "[Content_Types].xml", data: legacyContentTypes(len(sheets))},
		{name: "_rels/.rels", data: []byte(`<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`)},
		{name: "xl/workbook.xml", data: legacyWorkbookXML(sheets)},
		{name: "xl/_rels/workbook.xml.rels", data: legacyWorkbookRelationships(len(sheets))},
	}
	for index, sheet := range sheets {
		parts = append(parts, struct {
			name string
			data []byte
		}{name: fmt.Sprintf("xl/worksheets/sheet%d.xml", index+1), data: sheet.data})
	}
	for _, part := range parts {
		writer, err := archive.Create(part.name)
		if err != nil {
			_ = archive.Close()
			return nil, err
		}
		if _, err := writer.Write(part.data); err != nil {
			_ = archive.Close()
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return content.Bytes(), nil
}

func legacyContentTypes(sheetCount int) []byte {
	var output strings.Builder
	output.WriteString(`<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="`)
	output.WriteString(legacyWorkbookContentType)
	output.WriteString(`"/>`)
	for index := 1; index <= sheetCount; index++ {
		fmt.Fprintf(&output, `<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="%s"/>`, index, legacySheetContentType)
	}
	output.WriteString(`</Types>`)
	return []byte(output.String())
}

func legacyWorkbookXML(sheets []legacySheetPart) []byte {
	var output strings.Builder
	output.WriteString(`<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>`)
	for index, sheet := range sheets {
		state := ""
		switch sheet.visibility {
		case xls.WorkSheetHidden:
			state = ` state="hidden"`
		case xls.WorkSheetVeryHidden:
			state = ` state="veryHidden"`
		}
		fmt.Fprintf(&output, `<sheet name="%s" sheetId="%d" r:id="rId%d"%s/>`, escapeXML(sheet.name), index+1, index+1, state)
	}
	output.WriteString(`</sheets></workbook>`)
	return []byte(output.String())
}

func legacyWorkbookRelationships(sheetCount int) []byte {
	var output strings.Builder
	output.WriteString(`<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	for index := 1; index <= sheetCount; index++ {
		fmt.Fprintf(&output, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, index, index)
	}
	output.WriteString(`</Relationships>`)
	return []byte(output.String())
}
