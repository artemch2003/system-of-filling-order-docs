package orderfill

import (
	"errors"
	"testing"

	"order-fill/backend/services/document-service/internal/domain/brand"
)

func TestBuildOfficeTransferTargetsQuarterStock(t *testing.T) {
	office := newFakeWorkbook("Офис", tyumenLocationGrid("Август 2025",
		officeTransferTestRow("0001", "Лосьон", "4"),
		officeTransferTestRow("0002", "Маска", "10"),
		officeTransferTestRow("0003", "Гель", "1"),
	))
	warehouse := newFakeWorkbook("Склад", tyumenLocationGrid("Август 2025",
		officeTransferTestRow("0001", "Лосьон", "18"),
		officeTransferTestRow("0002", "Маска", "2"),
		officeTransferTestRow("0004", "Тоник", "2"),
	))

	plan, err := BuildOfficeTransfer(office, warehouse, "", brand.Rule("angiopharm"), TyumenMergeOptions{})
	if err != nil {
		t.Fatalf("build office transfer: %v", err)
	}
	if plan.Brand != "angiopharm" || len(plan.Rows) != 4 {
		t.Fatalf("brand = %q, rows = %d; want angiopharm with 4 rows", plan.Brand, len(plan.Rows))
	}
	type stocks struct{ office, warehouse, target, quantity float64 }
	want := map[string]stocks{
		"0001": {4, 18, 6, 2},
		"0002": {10, 2, 3, 0},
		"0003": {1, 0, 0, 0},
		"0004": {0, 2, 1, 1},
	}
	keys := map[string]bool{}
	for _, row := range plan.Rows {
		if row.Key == "" || keys[row.Key] {
			t.Errorf("missing or duplicate row key %q for article %q", row.Key, row.Article)
		}
		keys[row.Key] = true
		if row.TyumenStock == nil || row.DeliveryStock == nil || row.TargetStock == nil || row.Quantity == nil {
			t.Errorf("missing stock or quantity for article %q", row.Article)
			continue
		}
		got := stocks{*row.TyumenStock, *row.DeliveryStock, *row.TargetStock, *row.Quantity}
		if expected, ok := want[row.Article]; !ok || got != expected {
			t.Errorf("article %q stocks = %+v, want %+v", row.Article, got, expected)
		}
		delete(want, row.Article)
	}
}

func TestBuildOfficeTransferRejectsInvalidStock(t *testing.T) {
	for _, stock := range []string{"3,5", "-2", "не указан", "Inf"} {
		t.Run(stock, func(t *testing.T) {
			office := newFakeWorkbook("Офис", tyumenLocationGrid("Август 2025",
				officeTransferTestRow("A1", "Лосьон", ""),
			))
			warehouse := newFakeWorkbook("Склад", tyumenLocationGrid("Август 2025",
				officeTransferTestRow("A1", "Лосьон", stock),
			))
			_, err := BuildOfficeTransfer(office, warehouse, "2026-09", brand.Rule("angiopharm"), TyumenMergeOptions{})
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("error = %v, want ErrInvalidInput for stock %q", err, stock)
			}
		})
	}
}

func officeTransferTestRow(article, name, stock string) []string {
	return []string{article, name, "1", "1", "10", "", "", "A", "", "1", "", "", stock, "0"}
}
