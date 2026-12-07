package orderfill

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"slices"
	"strings"

	"order-fill/backend/services/document-service/internal/domain/normalize"
	"order-fill/backend/services/document-service/internal/domain/spreadsheet"
)

// TransitInvoice is one supplier invoice uploaded alongside the 1C workbook.
type TransitInvoice struct {
	Name    string
	Content []byte
}

// TransitPlan records the quantities and source rows available for review.
type TransitPlan struct {
	Rows     []TransitRow     `json:"rows"`
	Products []TransitProduct `json:"products"`
}

// TransitRow aggregates one invoice article across the accepted invoices.
type TransitRow struct {
	Key       string   `json:"key"`
	Article   string   `json:"article"`
	Name      string   `json:"name"`
	Quantity  float64  `json:"quantity"`
	TargetRow *int     `json:"target_row"`
	Warning   string   `json:"warning"`
	Files     []string `json:"files"`
}

// TransitProduct is an eligible destination in the 1C workbook.
type TransitProduct struct {
	Row     int    `json:"row"`
	Article string `json:"article"`
	Name    string `json:"name"`
}

const transitWarning = "Не удалось однозначно сопоставить. Рассчитайте вручную."

// BuildTransitPlan parses invoices and proposes non-conflicting destination rows.
func BuildTransitPlan(ctx context.Context, codec spreadsheet.Codec, source spreadsheet.Workbook, sourceName string, invoices []TransitInvoice) (TransitPlan, error) {
	if len(invoices) == 0 {
		return TransitPlan{}, fmt.Errorf("%w: загрузите хотя бы один оплаченный счёт", ErrInvalidInput)
	}
	if !containsTransitBrand(transitWorkbookHeader(source, sourceName, 14)) {
		return TransitPlan{}, fmt.Errorf("%w: в таблице не подтверждён бренд ANGIOPHARM", ErrInvalidInput)
	}
	_, products, _, err := transitSourceRows(source)
	if err != nil {
		return TransitPlan{}, err
	}
	totals := make(map[string]*transitTotal)
	order := make([]string, 0)
	digests := make(map[[sha256.Size]byte]bool)
	identities := make(map[string]bool)
	for _, invoice := range invoices {
		if err := ctx.Err(); err != nil {
			return TransitPlan{}, err
		}
		if len(invoice.Content) > maxTransitInvoiceBytes {
			return TransitPlan{}, fmt.Errorf("%w: счёт «%s» превышает допустимый размер 32 МиБ", ErrInvalidInput, invoice.Name)
		}
		digest := sha256.Sum256(invoice.Content)
		if digests[digest] {
			return TransitPlan{}, fmt.Errorf("%w: счёт «%s» загружен повторно", ErrInvalidInput, invoice.Name)
		}
		digests[digest] = true
		positions, identity, err := parseTransitInvoice(ctx, codec, invoice)
		if err != nil {
			return TransitPlan{}, err
		}
		if identity != "" {
			if identities[identity] {
				return TransitPlan{}, fmt.Errorf("%w: счёт «%s» с тем же номером и датой загружен повторно", ErrInvalidInput, invoice.Name)
			}
			identities[identity] = true
		}
		for _, position := range positions {
			key := transitArticle(position.article)
			total, ok := totals[key]
			if !ok {
				total = &transitTotal{row: TransitRow{Key: "transit:" + key, Article: position.article, Name: position.name}}
				totals[key] = total
				order = append(order, key)
			}
			total.conflicting = total.conflicting || cleanTransitName(total.row.Name) != cleanTransitName(position.name)
			total.row.Quantity += position.quantity
			if !validTransitQuantity(total.row.Quantity) {
				return TransitPlan{}, fmt.Errorf("%w: проверьте общее количество для артикула «%s»", ErrInvalidInput, total.row.Article)
			}
			if !slices.Contains(total.row.Files, invoice.Name) {
				total.row.Files = append(total.row.Files, invoice.Name)
			}
		}
	}
	return proposeTransitRows(totals, order, products), nil
}

type transitTotal struct {
	row         TransitRow
	conflicting bool
}

func proposeTransitRows(totals map[string]*transitTotal, order []string, products []TransitProduct) TransitPlan {
	byArticle := make(map[string][]TransitProduct)
	byMissingArticleName := make(map[string][]TransitProduct)
	for _, product := range products {
		if key := transitArticle(product.Article); key != "" {
			byArticle[key] = append(byArticle[key], product)
		} else if name := cleanTransitName(product.Name); name != "" {
			byMissingArticleName[name] = append(byMissingArticleName[name], product)
			if tokens := transitNameTokens(product.Name); tokens != "" && tokens != name {
				byMissingArticleName[tokens] = append(byMissingArticleName[tokens], product)
			}
		}
	}
	rows := make([]TransitRow, 0, len(order))
	used := make(map[int]bool)
	for _, key := range order {
		item := totals[key]
		row := item.row
		name := cleanTransitName(row.Name)
		volume := locationVolumeSignature(row.Name)
		candidates := make([]TransitProduct, 0, len(byArticle[key]))
		for _, product := range byArticle[key] {
			productName := cleanTransitName(product.Name)
			if compatibleTransitVolume(volume, locationVolumeSignature(product.Name)) &&
				(transitNameSimilarity(productName, name) >= 0.4 || key == "SM60" && productName == "пробник") {
				candidates = append(candidates, product)
			}
		}
		if len(candidates) == 0 {
			tokens := transitNameTokens(row.Name)
			for _, nameKey := range []string{name, tokens} {
				for _, product := range byMissingArticleName[nameKey] {
					if !slices.Contains(candidates, product) && compatibleTransitVolume(volume, locationVolumeSignature(product.Name)) &&
						(name == cleanTransitName(product.Name) || tokens == transitNameTokens(product.Name)) {
						candidates = append(candidates, product)
					}
				}
			}
		}
		candidates = preferTransitTarget(candidates, name)
		if !item.conflicting && len(candidates) == 1 && !used[candidates[0].Row] {
			row.TargetRow = new(candidates[0].Row)
			used[*row.TargetRow] = true
		} else {
			row.Warning = transitWarning
		}
		rows = append(rows, row)
	}
	return TransitPlan{Rows: rows, Products: products}
}

func preferTransitTarget(candidates []TransitProduct, name string) []TransitProduct {
	marked := make([]TransitProduct, 0, len(candidates))
	for _, candidate := range candidates {
		if strings.HasPrefix(normalize.NormalizeHeader(candidate.Name), "чз ") {
			marked = append(marked, candidate)
		}
	}
	if len(marked) != 0 {
		candidates = marked
	}
	if len(candidates) > 1 {
		exact := make([]TransitProduct, 0, len(candidates))
		for _, candidate := range candidates {
			if cleanTransitName(candidate.Name) == name {
				exact = append(exact, candidate)
			}
		}
		if len(exact) == 1 {
			return exact
		}
	}
	return candidates
}

func transitArticle(value string) string {
	return normalize.NormalizeArticle(value, normalize.ArticleOptions{PreserveHyphen: true})
}

func cleanTransitName(value string) string {
	text := normalize.NormalizeHeader(value)
	return strings.TrimPrefix(strings.TrimPrefix(text, "чз "), "ан ")
}

func transitNameTokens(value string) string {
	lower := strings.ToLower(value)
	var stripped strings.Builder
	end := 0
	for _, match := range locationVolumeMatches(lower) {
		stripped.WriteString(lower[end:match[0]])
		stripped.WriteByte(' ')
		end = match[1]
	}
	stripped.WriteString(lower[end:])
	tokens := strings.Fields(cleanTransitName(stripped.String()))
	tokens = slices.DeleteFunc(tokens, func(token string) bool {
		switch token {
		case "angiopharm", "на", "голову", "и":
			return true
		default:
			return false
		}
	})
	slices.Sort(tokens)
	return strings.Join(tokens, " ")
}

func compatibleTransitVolume(left, right string) bool {
	return left == "" || right == "" || left == right
}

func transitNameSimilarity(left, right string) float64 {
	left, right = normalize.NormalizeName(left), normalize.NormalizeName(right)
	if left == "" || right == "" {
		return 0
	}
	if left == right {
		return 1
	}
	a, b := []rune(left), []rune(right)
	// Excessively long names require review instead of quadratic fuzzy matching.
	if len(a) > 512 || len(b) > 512 {
		return 0
	}
	length := make([]int, len(b)+1)
	for _, x := range a {
		previous := 0
		for j, y := range b {
			old := length[j+1]
			if x == y {
				length[j+1] = previous + 1
			} else {
				length[j+1] = max(length[j+1], length[j])
			}
			previous = old
		}
	}
	return float64(2*length[len(b)]) / float64(len(a)+len(b))
}

func transitSourceRows(source spreadsheet.Workbook) (Detection, []TransitProduct, []int, error) {
	detection, err := DetectSourceColumns(source)
	if err != nil {
		return Detection{}, nil, nil, err
	}
	sheet := detection.Sheet
	bounds := sheet.Bounds()
	products := make([]TransitProduct, 0)
	var totalRows []int
	for row := detection.HeaderRow + 1; row <= bounds.MaxRow; row++ {
		name := strings.TrimSpace(sheet.Value(row, detection.Columns[ColumnName]))
		if isSourceTotalRow(detection, row, bounds.MaxColumn) || isTransitTotalLabel(name) {
			totalRows = append(totalRows, row)
			continue
		}
		if name != "" {
			products = append(products, TransitProduct{Row: row, Article: strings.TrimSpace(sheet.Value(row, detection.Columns[ColumnArticle])), Name: name})
		}
	}
	if len(products) == 0 {
		return Detection{}, nil, nil, fmt.Errorf("%w: в актуальной таблице нет товарных строк", ErrInvalidInput)
	}
	return detection, products, totalRows, nil
}

// ApplyTransitPlan replaces transit on the original sheet after checking the whole plan.
func ApplyTransitPlan(source spreadsheet.Workbook, plan TransitPlan) error {
	detection, products, totalRows, err := transitSourceRows(source)
	if err != nil {
		return err
	}
	if len(plan.Rows) == 0 {
		return fmt.Errorf("%w: в плане нет позиций счетов", ErrInvalidInput)
	}
	targets := make(map[int]bool, len(products))
	for _, product := range products {
		targets[product.Row] = true
	}
	assigned := make(map[int]float64, len(plan.Rows))
	var total float64
	for _, row := range plan.Rows {
		if !validTransitQuantity(row.Quantity) {
			return fmt.Errorf("%w: проверьте количество для артикула «%s»", ErrInvalidInput, row.Article)
		}
		if row.TargetRow == nil {
			continue
		}
		target := *row.TargetRow
		if !targets[target] {
			return fmt.Errorf("%w: строка %d не является товарной строкой актуальной таблицы", ErrInvalidInput, target)
		}
		if _, exists := assigned[target]; exists {
			return fmt.Errorf("%w: несколько позиций назначены строке %d актуальной таблицы", ErrInvalidInput, target)
		}
		assigned[target] = row.Quantity
		total += row.Quantity
	}
	if !validTransitQuantity(total) {
		return fmt.Errorf("%w: проверьте общее количество товаров в пути", ErrInvalidInput)
	}

	col := detection.Columns[ColumnInTransit]
	for _, product := range products {
		detection.Sheet.SetNumber(product.Row, col, assigned[product.Row])
	}
	for _, row := range totalRows {
		detection.Sheet.SetNumber(row, col, total)
	}
	return nil
}

func validTransitQuantity(quantity float64) bool {
	return quantity >= 0 && !math.IsInf(quantity, 0)
}
