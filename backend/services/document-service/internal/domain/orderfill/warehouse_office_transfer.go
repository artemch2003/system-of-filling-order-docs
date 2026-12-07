package orderfill

import (
	"fmt"
	"math"
	"strconv"

	"order-fill/backend/services/document-service/internal/domain/brand"
	"order-fill/backend/services/document-service/internal/domain/normalize"
	"order-fill/backend/services/document-service/internal/domain/spreadsheet"
)

// BuildOfficeTransfer plans transfers from the Tyumen warehouse to the office,
// aiming for a quarter of the combined stock at the office. It updates the
// underlying location workbooks through MergeTyumenSources.
func BuildOfficeTransfer(office, warehouse spreadsheet.Workbook, orderMonth string, rule brand.RuleConfig, opts TyumenMergeOptions) (WarehouseBalancePlan, error) {
	if office == nil || warehouse == nil {
		return WarehouseBalancePlan{}, fmt.Errorf("%w: загрузите обе таблицы Тюмени: офис и склад", ErrInvalidInput)
	}
	if err := validateOfficeTransferStock(office); err != nil {
		return WarehouseBalancePlan{}, fmt.Errorf("таблица офиса: %w", err)
	}
	if err := validateOfficeTransferStock(warehouse); err != nil {
		return WarehouseBalancePlan{}, fmt.Errorf("таблица склада: %w", err)
	}
	if orderMonth == "" {
		var err error
		orderMonth, _, err = InferOrderMonth(office)
		if err != nil {
			return WarehouseBalancePlan{}, fmt.Errorf("таблица офиса: %w", err)
		}
	}
	merged, err := MergeTyumenSources(office, warehouse, orderMonth, rule, opts)
	if err != nil {
		return WarehouseBalancePlan{}, err
	}
	detection, err := DetectSourceColumns(merged)
	if err != nil {
		return WarehouseBalancePlan{}, err
	}
	bounds := detection.Sheet.Bounds()
	officeColumn, warehouseColumn := 0, 0
	officeHeader := normalize.NormalizeHeader(tyumenLocationLabels[0])
	warehouseHeader := normalize.NormalizeHeader(tyumenLocationLabels[1])
	for column := 1; column <= bounds.MaxColumn; column++ {
		switch normalize.NormalizeHeader(detection.Sheet.Value(detection.HeaderRow, column)) {
		case officeHeader:
			officeColumn = column
		case warehouseHeader:
			warehouseColumn = column
		}
	}
	if officeColumn == 0 || warehouseColumn == 0 {
		return WarehouseBalancePlan{}, fmt.Errorf("%w: в объединённой таблице отсутствуют отдельные остатки офиса и склада", ErrInvalidInput)
	}
	plan := WarehouseBalancePlan{Brand: rule.Key, Rows: []WarehouseBalanceRow{}}
	for row := detection.HeaderRow + 1; row <= bounds.MaxRow; row++ {
		article, name, product := officeTransferProduct(detection, row, bounds.MaxColumn)
		if !product {
			continue
		}
		officeStock := readWarehouseStockValue(detection.Sheet.Value(row, officeColumn))
		warehouseStock := readWarehouseStockValue(detection.Sheet.Value(row, warehouseColumn))
		if officeStock == nil || warehouseStock == nil {
			return WarehouseBalancePlan{}, fmt.Errorf("%w: строка %d содержит неверные остатки офиса или склада", ErrInvalidInput, row)
		}
		target := math.Round(*officeStock*0.25 + *warehouseStock*0.25)
		quantity := min(*warehouseStock, max(0, target-*officeStock))
		plan.Rows = append(plan.Rows, WarehouseBalanceRow{
			Key: "office-transfer:" + strconv.Itoa(row), Article: article, Name: name,
			DeliveryStock: warehouseStock, TyumenStock: officeStock, TargetStock: new(target), Quantity: new(quantity),
		})
	}
	return plan, nil
}

func validateOfficeTransferStock(workbook spreadsheet.Workbook) error {
	detection, err := DetectSourceColumns(workbook)
	if err != nil {
		return err
	}
	bounds := detection.Sheet.Bounds()
	for row := detection.HeaderRow + 1; row <= bounds.MaxRow; row++ {
		if _, _, product := officeTransferProduct(detection, row, bounds.MaxColumn); !product {
			continue
		}
		stock := readWarehouseStockValue(detection.Sheet.Value(row, detection.Columns[ColumnStock]))
		if stock == nil || *stock != math.Trunc(*stock) {
			return fmt.Errorf("%w: остаток в строке %d должен быть целым неотрицательным числом", ErrInvalidInput, row)
		}
	}
	return nil
}

func officeTransferProduct(detection Detection, row, maxColumn int) (article, name string, product bool) {
	article = normalize.AsText(detection.Sheet.Value(row, detection.Columns[ColumnArticle]))
	name = normalize.AsText(detection.Sheet.Value(row, detection.Columns[ColumnName]))
	return article, name, (article != "" || name != "") && !isSourceTotalRow(detection, row, maxColumn) && !warehouseStockTotal(name)
}
