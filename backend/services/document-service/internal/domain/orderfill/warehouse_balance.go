package orderfill

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"strings"

	"order-fill/backend/services/document-service/internal/domain/brand"
	"order-fill/backend/services/document-service/internal/domain/normalize"
	"order-fill/backend/services/document-service/internal/domain/spreadsheet"
)

const WarehouseBalanceDefaultTyumenPercent = 30

const warehouseBalanceWarning = "Не удалось сопоставить, нужно рассчитать вручную"

type WarehouseBalancePlan struct {
	Brand string                `json:"brand"`
	Rows  []WarehouseBalanceRow `json:"rows"`
}

type WarehouseBalanceRow struct {
	Key           string   `json:"key"`
	Article       string   `json:"article"`
	Name          string   `json:"name"`
	Warning       string   `json:"warning"`
	DeliveryStock *float64 `json:"delivery_stock"`
	TyumenStock   *float64 `json:"tyumen_stock"`
	TargetStock   *float64 `json:"target_stock,omitempty"`
	Quantity      *float64 `json:"quantity"`
}

type warehouseBalanceLocation string

const (
	balanceDelivery warehouseBalanceLocation = "delivery"
	balanceTyumen   warehouseBalanceLocation = "tyumen"
)

type warehouseStockItem struct {
	product locationRow
	key     string
	volume  string
	stock   *float64
}

type warehouseStock struct {
	location warehouseBalanceLocation
	brand    string
	items    []warehouseStockItem
	groups   map[string][]int
}

var warehouseBalanceBrandAliases = map[string]*regexp.Regexp{
	"angiopharm":   regexp.MustCompile(`(?i)ангио|angiopharm`),
	"christina":    regexp.MustCompile(`(?i)кристин|кристи(?:\s|$)|christina`),
	"levissime":    regexp.MustCompile(`(?i)левис|levissime|leviss|лев\s`),
	"sothys":       regexp.MustCompile(`(?i)сотис|sothys`),
	"novacutan":    regexp.MustCompile(`(?i)новакутан|novacutan`),
	"skin_synergy": regexp.MustCompile(`(?i)skin.?synergy|скин.?синер`),
	"klapp":        regexp.MustCompile(`(?i)клапп|klapp`),
}

var warehouseBalanceOtherCity = regexp.MustCompile(`(?i)сургут|вартовск|уренго|москв|екатеринбург|тобольск|нефтеюганск|ноябрьск|салехард|ханты.?мансийск`)

// WarehouseBalanceQuantity recommends whole units from Delivery to Tyumen for
// known stocks and a validated share between zero and one hundred percent.
func WarehouseBalanceQuantity(delivery, tyumen, tyumenPercent float64) float64 {
	minimum := 0.0
	if tyumen <= 1 && delivery >= 4 && delivery <= 20 {
		minimum = 2
		if delivery >= 6 {
			minimum = 4
		}
	}
	proportional := math.Ceil((delivery+tyumen)*tyumenPercent/100 - tyumen - 1e-10)
	quantity := min(math.Floor(delivery), max(minimum, proportional))
	if quantity == 1 {
		return 0
	}
	return quantity
}

// BuildWarehouseBalance reads current stock independently of the sales period.
// Workbook metadata determines the locations, so either upload order works.
func BuildWarehouseBalance(first spreadsheet.Workbook, firstName string, second spreadsheet.Workbook, secondName string) (WarehouseBalancePlan, error) {
	delivery, err := readWarehouseStock(first, firstName)
	if err != nil {
		return WarehouseBalancePlan{}, err
	}
	tyumen, err := readWarehouseStock(second, secondName)
	if err != nil {
		return WarehouseBalancePlan{}, err
	}
	if delivery.location == tyumen.location {
		return WarehouseBalancePlan{}, fmt.Errorf("%w: загружены два одинаковых склада. Нужны склад Доставка и склад Тюмень", ErrInvalidInput)
	}
	if delivery.brand != tyumen.brand {
		return WarehouseBalancePlan{}, fmt.Errorf("%w: в таблицах указаны разные бренды. Загрузите два склада одного бренда", ErrInvalidInput)
	}
	if delivery.location == balanceTyumen {
		delivery, tyumen = tyumen, delivery
	}
	return WarehouseBalancePlan{Brand: delivery.brand, Rows: matchWarehouseStocks(delivery, tyumen)}, nil
}

// WarehouseBalanceExportRows preserves unresolved positions after the main
// list, including positions without a quantity yet.
func WarehouseBalanceExportRows(plan WarehouseBalancePlan) [][]any {
	rows := make([][]any, 0, len(plan.Rows))
	var review [][]any
	for _, row := range plan.Rows {
		var quantity any = ""
		if row.Quantity != nil {
			quantity = *row.Quantity
		}
		values := []any{row.Article, row.Name, quantity, row.Warning}
		if row.Warning != "" {
			review = append(review, values)
		} else if row.Quantity == nil || *row.Quantity != 0 {
			rows = append(rows, values)
		}
	}
	return append(rows, review...)
}

func readWarehouseStock(book spreadsheet.Workbook, fileName string) (warehouseStock, error) {
	if book == nil {
		return warehouseStock{}, fmt.Errorf("%w: загрузите обе таблицы остатков", ErrInvalidInput)
	}
	detection, metadata := warehouseStockDetection(book, fileName)
	if detection.Sheet == nil {
		return warehouseStock{}, fmt.Errorf("%w: в файле «%s» не найдены колонки названия и текущего остатка", ErrInvalidInput, fileName)
	}
	stock, err := inferWarehouseStock(metadata, fileName)
	if err != nil {
		return warehouseStock{}, err
	}
	rule := brand.Rule(stock.brand)
	articleOptions := brand.ArticleNormalizeOptions(rule)
	columns, sheet := detection.Columns, detection.Sheet
	bounds := sheet.Bounds()
	for row := detection.HeaderRow + 1; row <= bounds.MaxRow; row++ {
		name := normalize.AsText(sheet.Value(row, columns[ColumnName]))
		if name == "" || warehouseStockTotal(name) || isSourceTotalRow(detection, row, bounds.MaxColumn) {
			continue
		}
		article := ""
		if columns[ColumnArticle] != 0 {
			article = normalize.AsText(sheet.Value(row, columns[ColumnArticle]))
		}
		product := locationRow{articleRaw: article, article: normalize.NormalizeArticle(article, articleOptions), name: name}
		stock.add(warehouseStockItem{
			product: product,
			key:     locationProductKey(&product, rule),
			volume:  locationVolumeSignature(name),
			stock:   readWarehouseStockValue(sheet.Value(row, columns[ColumnStock])),
		}, rule)
	}
	return stock, nil
}

func warehouseStockDetection(book spreadsheet.Workbook, fileName string) (Detection, []string) {
	metadata := []string{fileName}
	metadataSize := len(fileName)
	var fallback Detection
	for _, sheet := range book.Sheets() {
		metadata = append(metadata, sheet.Name())
		if fallback.Sheet != nil {
			continue
		}
		bounds := sheet.Bounds()
		for row := 1; row <= min(bounds.MaxRow, scanRowLimit); row++ {
			columns := make(map[string]int, 3)
			for column := 1; column <= bounds.MaxColumn; column++ {
				value := normalize.AsText(sheet.Value(row, column))
				header := normalize.NormalizeHeader(value)
				if value != "" && metadataSize+len(value) <= 64<<10 {
					metadata = append(metadata, value)
					metadataSize += len(value) + 1
				}
				if header == "склад" && column < bounds.MaxColumn {
					location := normalize.AsText(sheet.Value(row, column+1))
					if location != "" && len(location) <= 128 {
						metadata = append(metadata, "Склад "+location)
					}
				}
				if columns[ColumnName] == 0 && isProductNameHeader(header) {
					columns[ColumnName] = column
				}
				if columns[ColumnArticle] == 0 && (strings.Contains(header, "артикул") || strings.HasPrefix(header, "арт") || strings.HasPrefix(header, "код")) {
					columns[ColumnArticle] = column
				}
				if columns[ColumnStock] == 0 && strings.Contains(header, "остаток") && !strings.Contains(header, "мес") && !strings.HasPrefix(header, "офис ") && !strings.HasPrefix(header, "склад ") {
					columns[ColumnStock] = column
				}
			}
			if columns[ColumnName] != 0 && columns[ColumnStock] != 0 {
				fallback = Detection{Sheet: sheet, SheetName: sheet.Name(), HeaderRow: row, Columns: columns}
				break
			}
		}
	}
	if standard, err := DetectSourceColumns(book); err == nil {
		return standard, metadata
	}
	return fallback, metadata
}

func inferWarehouseStock(metadata []string, fileName string) (warehouseStock, error) {
	stock := warehouseStock{groups: make(map[string][]int)}
	text := strings.Join(metadata, " ")
	for key, alias := range warehouseBalanceBrandAliases {
		if !alias.MatchString(text) {
			continue
		}
		if stock.brand != "" {
			return warehouseStock{}, fmt.Errorf("%w: в файле «%s» не удалось однозначно определить бренд. Укажите бренд в таблице или имени файла", ErrInvalidInput, fileName)
		}
		stock.brand = key
	}
	if stock.brand == "" {
		return warehouseStock{}, fmt.Errorf("%w: в файле «%s» не удалось однозначно определить бренд. Укажите бренд в таблице или имени файла", ErrInvalidInput, fileName)
	}
	if warehouseBalanceOtherCity.MatchString(text) {
		return warehouseStock{}, fmt.Errorf("%w: в файле «%s» указан другой город. Разрешены только склад Тюмень и склад Доставка", ErrInvalidInput, fileName)
	}
	for _, value := range metadata {
		fields := strings.Fields(normalize.NormalizeHeader(value))
		if len(fields) < 2 || fields[0] != "склад" && fields[0] != "офис" {
			continue
		}
		var location warehouseBalanceLocation
		switch fields[1] {
		case "доставка":
			location = balanceDelivery
		case "тюмень", "тюмени":
			location = balanceTyumen
		default:
			return warehouseStock{}, fmt.Errorf("%w: в файле «%s» указан неподдерживаемый склад: «%s»", ErrInvalidInput, fileName, value)
		}
		if stock.location != "" && stock.location != location {
			return warehouseStock{}, fmt.Errorf("%w: в файле «%s» указаны разные склады. Нужна отдельная таблица одного склада", ErrInvalidInput, fileName)
		}
		stock.location = location
	}
	if stock.location == "" {
		text = strings.ToLower(text)
		delivery, tyumen := strings.Contains(text, "доставк"), strings.Contains(text, "тюмен")
		switch {
		case delivery && !tyumen:
			stock.location = balanceDelivery
		case tyumen && !delivery:
			stock.location = balanceTyumen
		default:
			return warehouseStock{}, fmt.Errorf("%w: в файле «%s» не удалось однозначно определить склад. Нужен склад Доставка или склад Тюмень", ErrInvalidInput, fileName)
		}
	}
	return stock, nil
}

func warehouseStockTotal(name string) bool {
	fields := strings.Fields(normalize.NormalizeHeader(name))
	return len(fields) > 0 && (fields[0] == "итого" || fields[0] == "всего" || fields[0] == "total")
}

func readWarehouseStockValue(raw string) *float64 {
	if strings.TrimSpace(raw) == "" {
		return new(0.0)
	}
	value, ok := normalize.ParseNumber(raw)
	if !ok || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}
	return new(value)
}

func (stock *warehouseStock) add(item warehouseStockItem, rule brand.RuleConfig) {
	for _, index := range stock.groups[item.key] {
		other := &stock.items[index]
		if !compatibleWarehouseStock(item, *other, rule) {
			continue
		}
		if other.stock == nil || item.stock == nil || math.IsInf(*other.stock+*item.stock, 0) {
			other.stock = nil
		} else {
			*other.stock += *item.stock
		}
		return
	}
	stock.groups[item.key] = append(stock.groups[item.key], len(stock.items))
	stock.items = append(stock.items, item)
}

func matchWarehouseStocks(delivery, tyumen warehouseStock) []WarehouseBalanceRow {
	rule := brand.Rule(delivery.brand)
	used := make([]bool, len(tyumen.items))
	matches := make(map[int]int)
	resolveUniqueStockMatches(delivery, tyumen, rule, used, matches, false)
	resolveUniqueStockMatches(delivery, tyumen, rule, used, matches, true)
	rows := make([]WarehouseBalanceRow, 0, len(delivery.items)+len(tyumen.items))
	for i, item := range delivery.items {
		row := WarehouseBalanceRow{Article: item.product.articleRaw, Name: item.product.name, DeliveryStock: item.stock, Warning: warehouseBalanceWarning}
		if j, ok := matches[i]; ok {
			other := tyumen.items[j]
			row.Article = cmp.Or(row.Article, other.product.articleRaw)
			row.TyumenStock = other.stock
			if item.stock != nil && other.stock != nil && !math.IsInf(*item.stock+*other.stock, 0) {
				row.Quantity = new(WarehouseBalanceQuantity(*item.stock, *other.stock, WarehouseBalanceDefaultTyumenPercent))
				row.Warning = ""
			}
		}
		rows = append(rows, row)
	}
	for j, item := range tyumen.items {
		if !used[j] {
			rows = append(rows, WarehouseBalanceRow{Article: item.product.articleRaw, Name: item.product.name, TyumenStock: item.stock, Warning: warehouseBalanceWarning})
		}
	}
	for i := range rows {
		rows[i].Key = fmt.Sprintf("balance:%d", i+1)
	}
	return rows
}

func resolveUniqueStockMatches(delivery, tyumen warehouseStock, rule brand.RuleConfig, used []bool, matches map[int]int, fallback bool) {
	var withoutArticle []int
	if fallback {
		for j, item := range tyumen.items {
			if item.product.article == "" && !used[j] {
				withoutArticle = append(withoutArticle, j)
			}
		}
	}
	leftCandidates := make(map[int][]int)
	rightCounts := make(map[int]int)
	for i, item := range delivery.items {
		if _, paired := matches[i]; paired {
			continue
		}
		addCandidate := func(j int) {
			if !used[j] && compatibleWarehouseStock(item, tyumen.items[j], rule) {
				leftCandidates[i] = append(leftCandidates[i], j)
				rightCounts[j]++
			}
		}
		exact := tyumen.groups[item.key]
		switch {
		case !fallback:
			for _, j := range exact {
				addCandidate(j)
			}
		case len(exact) != 0:
			// An unresolved article group stays in review instead of
			// reaching for a row outside its group.
			continue
		case item.product.article == "":
			for j := range tyumen.items {
				addCandidate(j)
			}
		default:
			for _, j := range withoutArticle {
				addCandidate(j)
			}
		}
	}
	for i, candidates := range leftCandidates {
		if len(candidates) == 1 && rightCounts[candidates[0]] == 1 {
			j := candidates[0]
			matches[i], used[j] = j, true
		}
	}
}

func compatibleWarehouseStock(left, right warehouseStockItem, rule brand.RuleConfig) bool {
	if left.volume != right.volume {
		return false
	}
	if compatibleLocationProducts(&left.product, &right.product, rule) {
		return true
	}
	return hasChzPrefix(left.product.name) != hasChzPrefix(right.product.name) && warehouseBalanceCloseNames(left.product.name, right.product.name, rule)
}

func warehouseBalanceCloseNames(left, right string, rule brand.RuleConfig) bool {
	a := []rune(locationComparableName(left, rule))
	b := []rune(locationComparableName(right, rule))
	// This expensive fallback is only for product captions. Long metadata
	// accidentally sitting in a product cell is left for manual review.
	if len(a) == 0 || len(b) == 0 || max(len(a), len(b)) > 1024 || 20*min(len(a), len(b)) < 9*(len(a)+len(b)) {
		return false
	}
	lcs := make([]int, len(b)+1)
	for _, next := range a {
		previous := 0
		for j, char := range b {
			before := lcs[j+1]
			if next == char {
				lcs[j+1] = previous + 1
			} else {
				lcs[j+1] = max(lcs[j], before)
			}
			previous = before
		}
	}
	return 20*lcs[len(b)] >= 9*(len(a)+len(b))
}
