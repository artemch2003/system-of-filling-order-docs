package orderfill

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestWarehouseBalanceQuantity(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name                              string
		delivery, tyumen, percent, wanted float64
	}{
		{"default", 200, 25, 30, 43},
		{"Tyumen above target", 200, 250, 30, 0},
		{"all to Tyumen", 13, 1, 100, 13},
		{"one unit becomes zero", 1, 0, 100, 0},
		{"small stock minimum", 5, 1, 0, 2},
		{"medium stock minimum", 6, 1, 0, 4},
		{"ratio above minimum", 20, 1, 30, 6},
		{"no minimum with two in Tyumen", 13, 2, 0, 0},
		{"no minimum beyond twenty", 21, 0, 0, 0},
		{"fractional share", 24, 5, 31.5, 5},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := WarehouseBalanceQuantity(test.delivery, test.tyumen, test.percent); got != test.wanted {
				t.Errorf("quantity = %v, want %v", got, test.wanted)
			}
		})
	}
}

func TestWarehouseBalanceMatchesStocksWithoutSales(t *testing.T) {
	t.Parallel()
	delivery := balanceWorkbook("Доставка", "ANGIOPHARM",
		[]string{"001", "Крем 50 мл", "150"},
		[]string{"001", "ЧЗ Крем 50 мл", "50"},
		[]string{"001", "Крем 500 мл", "80"},
		[]string{"002", "Тоник", ""},
		[]string{"003", "Маска", "неизвестно"},
		[]string{"004", "Гель", "44"},
		[]string{"", "Итого", "324"},
	)
	tyumen := balanceWorkbook("Тюмень", "ANGIOPHARM",
		[]string{"001", "Крем 50 мл", "25"},
		[]string{"002", "Тоник", "0"},
		[]string{"003", "Маска", "0"},
		[]string{"005", "Гель", "0"},
	)
	plan, err := BuildWarehouseBalance(tyumen, "тюмень.xlsx", delivery, "доставка.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Brand != "angiopharm" || len(plan.Rows) != 6 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	assertBalanceRow(t, plan.Rows[0], "001", "Крем 50 мл", new(200.0), new(25.0), new(43.0), false)
	assertBalanceRow(t, plan.Rows[1], "001", "Крем 500 мл", new(80.0), nil, nil, true)
	assertBalanceRow(t, plan.Rows[2], "002", "Тоник", new(0.0), new(0.0), new(0.0), false)
	assertBalanceRow(t, plan.Rows[3], "003", "Маска", nil, new(0.0), nil, true)
	assertBalanceRow(t, plan.Rows[4], "004", "Гель", new(44.0), nil, nil, true)
	assertBalanceRow(t, plan.Rows[5], "005", "Гель", nil, new(0.0), nil, true)
	forward, err := BuildWarehouseBalance(delivery, "доставка.xlsx", tyumen, "тюмень.xlsx")
	if err != nil || !reflect.DeepEqual(plan, forward) {
		t.Fatalf("reverse-order result differs: %+v, %v", forward, err)
	}
}

func TestWarehouseBalanceUsesBrandArticleAliasesAndRejectsAmbiguousFallback(t *testing.T) {
	t.Parallel()
	const name = "Крем 50 мл"
	delivery := balanceWorkbook("Доставка", "LeviSsime", []string{"MT010", name, "150"}, []string{"007", "Гель", "18"}, []string{"008", "Гель", "8"})
	tyumen := balanceWorkbook("Тюмень", "LeviSsime", []string{"010", "ЧЗ " + name, "25"}, []string{"", "Гель", "15"})
	plan, err := BuildWarehouseBalance(delivery, "доставка.xlsx", tyumen, "тюмень.xlsx")
	if err != nil || len(plan.Rows) != 4 {
		t.Fatalf("unexpected plan: %+v, %v", plan, err)
	}
	assertBalanceRow(t, plan.Rows[0], "MT010", name, new(150.0), new(25.0), new(28.0), false)
	for _, row := range plan.Rows[1:] {
		if row.Warning == "" || row.Quantity != nil {
			t.Errorf("unexpectedly resolved ambiguous row %+v", row)
		}
	}
}

func TestWarehouseBalanceSupportsKnownBrandsAndUnambiguousNameFallback(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ label, key string }{
		{"ANGIOPHARM", "angiopharm"}, {"CHRISTINA", "christina"}, {"LeviSsime", "levissime"},
		{"SOTHYS", "sothys"}, {"NOVACUTAN", "novacutan"}, {"Skin Synergy", "skin_synergy"}, {"KLAPP", "klapp"},
	} {
		t.Run(test.key, func(t *testing.T) {
			delivery := balanceWorkbook("Доставка", test.label, []string{"009", "Гель для лица 100 мл", "100"})
			tyumen := balanceWorkbook("Тюмень", test.label, []string{"", "ЧЗ Гель для лица 100 мл", "10"})
			plan, err := BuildWarehouseBalance(delivery, "первая.xlsx", tyumen, "вторая.xlsx")
			if err != nil || plan.Brand != test.key || len(plan.Rows) != 1 {
				t.Fatalf("unexpected plan: %+v, %v", plan, err)
			}
			assertBalanceRow(t, plan.Rows[0], "009", "Гель для лица 100 мл", new(100.0), new(10.0), new(23.0), false)
		})
	}
}

func TestWarehouseBalanceRejectsConflictingSources(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, location, brand, message string
	}{
		{"wrong brand", "Тюмень", "CHRISTINA", "разные бренды"},
		{"ambiguous brand", "Тюмень", "ANGIOPHARM CHRISTINA", "однозначно определить бренд"},
		{"wrong city", "Доставка Сургут", "ANGIOPHARM", "другой город"},
		{"unsupported warehouse", "Основной", "ANGIOPHARM", "неподдерживаемый склад"},
		{"same warehouse", "Доставка", "ANGIOPHARM", "одинаковых склада"},
	} {
		t.Run(test.name, func(t *testing.T) {
			first := balanceWorkbook("Доставка", "ANGIOPHARM", []string{"007", "Гель", "18"})
			second := balanceWorkbook(test.location, test.brand, []string{"007", "Гель", "18"})
			_, err := BuildWarehouseBalance(first, "первая.xlsx", second, "вторая.xlsx")
			if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), test.message) {
				t.Errorf("error = %v, want invalid input with %q", err, test.message)
			}
		})
	}
}

func TestWarehouseBalanceExportRowsKeepsReviewAfterTransfers(t *testing.T) {
	t.Parallel()
	plan := WarehouseBalancePlan{Rows: []WarehouseBalanceRow{
		{Article: "001", Name: "Крем", Warning: "Проверьте"},
		{Article: "002", Name: "Гель", Quantity: new(0.0)},
		{Article: "003", Name: "Тоник", Quantity: new(1.0)},
		{Article: "004", Name: "Маска", Quantity: new(0.0), Warning: "Проверьте"},
	}}
	want := [][]any{{"003", "Тоник", 1.0, ""}, {"001", "Крем", "", "Проверьте"}, {"004", "Маска", 0.0, "Проверьте"}}
	if got := WarehouseBalanceExportRows(plan); !reflect.DeepEqual(got, want) {
		t.Errorf("export = %#v, want %#v", got, want)
	}
}

func balanceWorkbook(location, brand string, rows ...[]string) *fakeWorkbook {
	return newFakeWorkbook("Остатки", append([][]string{
		{brand}, {"Склад", location}, {"Артикул", "Название", "Остаток"},
	}, rows...))
}

func assertBalanceRow(t *testing.T, row WarehouseBalanceRow, article, name string, delivery, tyumen, quantity *float64, warning bool) {
	t.Helper()
	if row.Key == "" || row.Article != article || row.Name != name || (row.Warning != "") != warning {
		t.Errorf("identity/review = %+v, want %q %q warning=%v", row, article, name, warning)
	}
	if !reflect.DeepEqual(row.DeliveryStock, delivery) || !reflect.DeepEqual(row.TyumenStock, tyumen) || !reflect.DeepEqual(row.Quantity, quantity) {
		t.Errorf("stocks or quantity differ for %+v", row)
	}
}
