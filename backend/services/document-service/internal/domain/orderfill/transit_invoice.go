package orderfill

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"order-fill/backend/services/document-service/internal/domain/normalize"
	"order-fill/backend/services/document-service/internal/domain/spreadsheet"
)

const (
	maxTransitInvoiceBytes = 32 << 20
	maxTransitPDFTextBytes = 4 << 20
)

var (
	transitInvoiceIdentity = regexp.MustCompile(`(?i)сч[её]т(?:\s+на\s+оплату)?\s*№\s*(\S+)\s+от\s+(\d{2}\.\d{2}\.\d{4})`)
	transitInvoiceTotal    = regexp.MustCompile(`(?i)всего\s+наименований\s*[:.]?\s*(\d+)`)
	transitArticleHeading  = regexp.MustCompile(`(?i)(?:^|[[:space:]])(арт(?:икул)?\.?)[[:space:]]`)
	transitProductHeading  = regexp.MustCompile(`(?i)(?:наименование|номенклатура|название|товар)`)
	transitUnitHeading     = regexp.MustCompile(`(?i)(?:единица|ед\.?\s*изм\.?)`)
	transitQuantityHeading = regexp.MustCompile(`(?i)(?:кол\s*[.‐-]?\s*во|количество)`)
	transitPriceHeading    = regexp.MustCompile(`(?i)(?:цена|сумма|стоимость)`)
	transitPDFLineNumber   = regexp.MustCompile(`^\s*(\d+)[.)]?\s+(\S+)`)
	transitNumericValue    = regexp.MustCompile(`^[+]?\d+(?:[.,]\d+)?$`)
)

type transitInvoicePosition struct {
	article  string
	name     string
	quantity float64
}

func parseTransitInvoice(ctx context.Context, codec spreadsheet.Codec, invoice TransitInvoice) ([]transitInvoicePosition, string, error) {
	switch strings.ToLower(path.Ext(invoice.Name)) {
	case ".pdf":
		text, err := extractTransitPDF(ctx, invoice)
		if err != nil {
			return nil, "", err
		}
		return parseTransitPDFText(text, invoice.Name)
	case ".xlsx", ".xlsm", ".xls":
		book, err := spreadsheet.LoadInput(codec, invoice.Content, invoice.Name)
		if err != nil {
			return nil, "", fmt.Errorf("%w: не удалось открыть счёт Excel «%s»: %v", ErrInvalidInput, invoice.Name, err)
		}
		return parseTransitExcel(book, invoice.Name)
	default:
		return nil, "", fmt.Errorf("%w: счёт «%s» должен быть в формате PDF, XLSX, XLSM или XLS", ErrInvalidInput, invoice.Name)
	}
}

func transitWorkbookHeader(book spreadsheet.Workbook, fileName string, maxRows int) string {
	var header strings.Builder
	header.WriteString(fileName)
	for _, sheet := range book.Sheets() {
		header.WriteByte(' ')
		header.WriteString(sheet.Name())
		bounds := sheet.Bounds()
		for row := 1; row <= min(bounds.MaxRow, maxRows); row++ {
			for col := 1; col <= bounds.MaxColumn; col++ {
				if value := strings.TrimSpace(sheet.Value(row, col)); value != "" {
					const maxHeaderBytes = 64 << 10
					if header.Len() >= maxHeaderBytes {
						return header.String()
					}
					header.WriteByte(' ')
					header.WriteString(value[:min(len(value), maxHeaderBytes-header.Len())])
				}
			}
		}
	}
	return header.String()
}

func containsTransitBrand(value string) bool {
	text := strings.ToLower(value)
	return strings.Contains(text, "ангиофарм") || strings.Contains(text, "angiopharm")
}

func isTransitTotalLabel(value string) bool {
	header := normalize.NormalizeHeader(value)
	first, _, _ := strings.Cut(header, " ")
	return first == "итого" || first == "всего" || first == "total"
}

func transitIdentity(text string) string {
	match := transitInvoiceIdentity.FindStringSubmatch(strings.Join(strings.Fields(text), " "))
	if match == nil {
		return ""
	}
	return strings.ToLower(match[1]) + ":" + match[2]
}

func parseTransitExcel(book spreadsheet.Workbook, name string) ([]transitInvoicePosition, string, error) {
	metadata := transitWorkbookHeader(book, name, 100)
	if !containsTransitBrand(metadata) {
		return nil, "", fmt.Errorf("%w: в счёте «%s» не подтверждён ANGIOPHARM", ErrInvalidInput, name)
	}
	var positions []transitInvoicePosition
	for _, sheet := range book.Sheets() {
		columns, header := findTransitInvoiceColumns(sheet)
		if header == 0 {
			continue
		}
		for row := header + 1; row <= sheet.Bounds().MaxRow; row++ {
			product := strings.TrimSpace(sheet.Value(row, columns.name))
			article := strings.TrimSpace(sheet.Value(row, columns.article))
			if isTransitTotalLabel(product) || isTransitTotalLabel(article) {
				continue
			}
			quantityText := strings.TrimSpace(sheet.Value(row, columns.quantity))
			// Footer messages without a quantity are outside the invoice table.
			if article == "" && quantityText == "" {
				continue
			}
			quantity, valid := parseTransitQuantity(quantityText)
			if !valid {
				return nil, "", fmt.Errorf("%w: не прочитано количество в строке %d счёта «%s»", ErrInvalidInput, row, name)
			}
			if transitArticle(article) == "" || product == "" {
				return nil, "", fmt.Errorf("%w: не прочитана строка %d счёта «%s»", ErrInvalidInput, row, name)
			}
			positions = append(positions, transitInvoicePosition{article: article, name: product, quantity: quantity})
		}
	}
	if len(positions) == 0 {
		return nil, "", fmt.Errorf("%w: в счёте Excel «%s» не найдены позиции с артикулом, названием и количеством", ErrInvalidInput, name)
	}
	return positions, transitIdentity(metadata), nil
}

type transitInvoiceColumns struct {
	article  int
	name     int
	quantity int
}

func findTransitInvoiceColumns(sheet spreadsheet.Sheet) (transitInvoiceColumns, int) {
	bounds := sheet.Bounds()
	for row := 1; row <= min(bounds.MaxRow, 100); row++ {
		var columns transitInvoiceColumns
		for col := 1; col <= bounds.MaxColumn; col++ {
			header := normalize.NormalizeHeader(sheet.Value(row, col))
			switch {
			case columns.article == 0 && (header == "арт" || strings.Contains(header, "артикул")):
				columns.article = col
			case columns.name == 0 && isProductNameHeader(header):
				columns.name = col
			case columns.quantity == 0 && isTransitQuantityHeader(header):
				columns.quantity = col
			}
		}
		if columns.article > 0 && columns.name > 0 && columns.quantity > 0 {
			return columns, row
		}
	}
	return transitInvoiceColumns{}, 0
}

func isTransitQuantityHeader(header string) bool {
	switch header {
	case "кол во", "количество", "заказано", "заказ":
		return true
	default:
		return false
	}
}

func parseTransitQuantity(value string) (float64, bool) {
	normalized := strings.ReplaceAll(strings.Join(strings.Fields(value), ""), ",", ".")
	if !transitNumericValue.MatchString(normalized) {
		return 0, false
	}
	number, err := strconv.ParseFloat(normalized, 64)
	return number, err == nil && validTransitQuantity(number)
}

func extractTransitPDF(ctx context.Context, invoice TransitInvoice) (string, error) {
	pdfCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	// File names never become arguments. Poppler reads the uploaded bytes on stdin.
	cmd := exec.CommandContext(pdfCtx, "pdftotext", "-layout", "-enc", "UTF-8", "-", "-")
	cmd.Stdin = bytes.NewReader(invoice.Content)
	var output transitPDFOutput
	cmd.Stdout = &output
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if errors.Is(err, exec.ErrNotFound) {
			return "", fmt.Errorf("запустить обработчик PDF: %w", err)
		}
		return "", fmt.Errorf("%w: не удалось прочитать PDF «%s». Загрузите счёт с текстовым слоем или Excel", ErrInvalidInput, invoice.Name)
	}
	return output.buffer.String(), nil
}

type transitPDFOutput struct {
	buffer bytes.Buffer
}

func (output *transitPDFOutput) Write(data []byte) (int, error) {
	if len(data) > maxTransitPDFTextBytes-output.buffer.Len() {
		return 0, fmt.Errorf("слишком большой текст PDF")
	}
	return output.buffer.Write(data)
}

type transitPDFColumns struct {
	article  int
	name     int
	unit     int
	quantity int
	price    int
}

func parseTransitPDFText(text, name string) ([]transitInvoicePosition, string, error) {
	text = strings.ReplaceAll(text, "\f", "\n")
	if strings.TrimSpace(text) == "" {
		return nil, "", fmt.Errorf("%w: в PDF «%s» отсутствует текстовый слой", ErrInvalidInput, name)
	}
	if !containsTransitBrand(text) {
		return nil, "", fmt.Errorf("%w: в PDF «%s» не подтверждён ANGIOPHARM", ErrInvalidInput, name)
	}

	var positions []transitInvoicePosition
	var columns transitPDFColumns
	inTable := false
	for line := range strings.SplitSeq(text, "\n") {
		if header, ok := readTransitPDFHeader(line); ok {
			columns = header
			inTable = true
			continue
		}
		if !inTable || strings.TrimSpace(line) == "" {
			continue
		}
		if isTransitTotalLabel(line) {
			inTable = false
			continue
		}
		content := []rune(line)
		if indices := transitPDFLineNumber.FindStringSubmatchIndex(line); indices != nil && utf8.RuneCountInString(line[:indices[2]]) < columns.article {
			articleStart := utf8.RuneCountInString(line[:indices[4]])
			article := line[indices[4]:indices[5]]
			product := transitPDFRange(content, min(columns.name, utf8.RuneCountInString(line[:indices[5]])), columns.unit)
			quantity, ok := parseTransitPDFQuantity(content, columns)
			if !ok || articleStart < columns.article-3 || articleStart >= columns.name || transitArticle(article) == "" || product == "" {
				return nil, "", fmt.Errorf("%w: не удалось разобрать позицию %s в PDF «%s»", ErrInvalidInput, line[indices[2]:indices[3]], name)
			}
			positions = append(positions, transitInvoicePosition{article: article, name: product, quantity: quantity})
			continue
		}
		if len(positions) > 0 && transitPDFRange(content, 0, columns.name) == "" &&
			transitPDFRange(content, columns.unit, len(content)) == "" {
			if continuation := transitPDFRange(content, columns.name, columns.unit); continuation != "" {
				positions[len(positions)-1].name += " " + continuation
			}
		}
	}
	if len(positions) == 0 {
		return nil, "", fmt.Errorf("%w: в PDF «%s» не найдены позиции. Проверьте текстовый слой и колонки счёта", ErrInvalidInput, name)
	}
	if expected := transitInvoiceTotal.FindStringSubmatch(text); expected != nil {
		count, err := strconv.Atoi(expected[1])
		if err != nil || count != len(positions) {
			return nil, "", fmt.Errorf("%w: в PDF «%s» прочитано %d позиций из %s. Проверьте формат счёта", ErrInvalidInput, name, len(positions), expected[1])
		}
	}
	return positions, transitIdentity(text), nil
}

func readTransitPDFHeader(line string) (transitPDFColumns, bool) {
	article := transitArticleHeading.FindStringSubmatchIndex(line)
	name := transitProductHeading.FindStringIndex(line)
	unit := transitUnitHeading.FindStringIndex(line)
	quantity := transitQuantityHeading.FindStringIndex(line)
	if article == nil || name == nil || unit == nil || quantity == nil ||
		article[2] >= name[0] || name[0] >= unit[0] || unit[0] >= quantity[0] {
		return transitPDFColumns{}, false
	}
	column := func(byteIndex int) int { return utf8.RuneCountInString(line[:byteIndex]) }
	price := -1
	if match := transitPriceHeading.FindStringIndex(line[quantity[1]:]); match != nil {
		price = column(quantity[1] + match[0])
	}
	return transitPDFColumns{article: column(article[2]), name: column(name[0]), unit: column(unit[0]), quantity: column(quantity[0]), price: price}, true
}

func transitPDFRange(line []rune, start, end int) string {
	if end <= start || start >= len(line) {
		return ""
	}
	return strings.TrimSpace(string(line[start:min(end, len(line))]))
}

func parseTransitPDFQuantity(line []rune, columns transitPDFColumns) (float64, bool) {
	end := len(line)
	if columns.price > 0 {
		end = min(end, columns.price)
	}
	raw := transitPDFRange(line, max(columns.unit+1, columns.quantity-3), end)
	return parseTransitQuantity(raw)
}
