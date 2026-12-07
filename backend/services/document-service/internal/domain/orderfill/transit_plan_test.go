package orderfill

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"order-fill/backend/services/document-service/internal/adapter/outbound/xlsx"
	"order-fill/backend/services/document-service/internal/domain/spreadsheet"
)

func TestTransitPlanSumsInvoicesPrefersChzAndReplacesOnlyTransit(t *testing.T) {
	source := newTransitSource()
	codec := xlsx.NewCodec()
	invoices := []TransitInvoice{
		transitExcelFixture(t, codec, "one.xlsx", "ANGIOPHARM Счёт на оплату № 12 от 06.11.2026", [][]any{
			{"AA04", "Сыворотка с ниацинамидом 30 мл", 10},
			{"ZZ99", "Нет в таблице", 2},
			{"CL23", "Гель 500 мл", 4},
			{"SM60", "Набор дополнительных проб", 1},
			{"NO-CODE", "Пенка на голову 50 мл", 3},
		}),
		transitExcelFixture(t, codec, "two.xlsx", "ANGIOPHARM Счёт № 13 от 07.11.2026", [][]any{
			{"AA04", "Сыворотка с ниацинамидом 30 мл", 5},
		}),
	}
	plan, err := BuildTransitPlan(t.Context(), codec, source, "1С.xlsx", invoices)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Rows) != 5 || len(plan.Products) != 5 {
		t.Fatalf("plan row counts = %d / %d, want five / five", len(plan.Rows), len(plan.Products))
	}
	first := plan.Rows[0]
	if first.Key != "transit:AA04" || first.Quantity != 15 || first.TargetRow == nil || *first.TargetRow != 4 || len(first.Files) != 2 {
		t.Fatalf("aggregated and matched row = %+v", first)
	}
	for _, i := range []int{1, 2} {
		if plan.Rows[i].TargetRow != nil || plan.Rows[i].Warning == "" {
			t.Fatalf("row %d should go to review: %+v", i, plan.Rows[i])
		}
	}
	for i, productRow := range map[int]int{3: 6, 4: 7} {
		if got := plan.Rows[i].TargetRow; got == nil || *got != productRow {
			t.Fatalf("row %d was not assigned to product row %d: %+v", i, productRow, plan.Rows[i])
		}
	}
	sheet := source.Sheets()[0]
	if sheet.Value(4, 4) != "12" {
		t.Fatal("building a plan mutated the source")
	}
	if err := ApplyTransitPlan(source, plan); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"0", "15", "0", "1", "3", "19"} {
		if got := sheet.Value(i+3, 4); got != want {
			t.Errorf("transit at row %d = %s, want %s", i+3, got, want)
		}
	}
	if sheet.Value(4, 3) != "3" || sheet.Value(4, 5) != "4" || sheet.Value(4, 6) != "2" || sheet.Value(4, 7) != "текст" {
		t.Fatal("apply changed non-transit cells")
	}
}

func TestTransitRejectsDuplicateAndInvalidInvoices(t *testing.T) {
	codec := xlsx.NewCodec()
	first := transitExcelFixture(t, codec, "one.xlsx", "ANGIOPHARM Счёт № 12 от 06.11.2026", [][]any{{"AA04", "Крем", 4}})
	tests := []struct {
		name     string
		invoices []TransitInvoice
		message  string
	}{
		{
			name: "same bytes with a different name", message: "загружен повторно",
			invoices: []TransitInvoice{first, {Name: "copy.xlsx", Content: first.Content}},
		},
		{
			name: "same invoice identity", message: "тем же номером и датой",
			invoices: []TransitInvoice{first, transitExcelFixture(t, codec, "other.xlsx", "ANGIOPHARM СЧЕТ № 12 от 06.11.2026", [][]any{{"AA04", "Крем", 4}})},
		},
		{
			name: "quantity with unrelated text", message: "не прочитано количество",
			invoices: []TransitInvoice{transitExcelFixture(t, codec, "invalid.xlsx", "ANGIOPHARM", [][]any{{"AA04", "Крем", "после 5"}})},
		},
		{
			name: "wrong brand", message: "не подтверждён ANGIOPHARM",
			invoices: []TransitInvoice{transitExcelFixture(t, codec, "other.xlsx", "SOTHYS", [][]any{{"AA04", "Крем", 4}})},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := BuildTransitPlan(t.Context(), codec, newTransitSource(), "1С.xlsx", test.invoices)
			if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), test.message) {
				t.Fatalf("got %v, want invalid input: %s", err, test.message)
			}
		})
	}
}

func TestTransitApplyInvalidDestinationLeavesWorkbookUnchanged(t *testing.T) {
	for _, test := range []struct {
		name   string
		target int
		want   string
	}{
		{name: "duplicate target", target: 4, want: "несколько позиций"},
		{name: "target is a total row", target: 8, want: "не является товарной строкой"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := newTransitSource()
			plan := TransitPlan{Rows: []TransitRow{
				{Article: "AA04", TargetRow: new(4), Quantity: 10},
				{Article: "AA05", TargetRow: new(test.target), Quantity: 2},
			}}
			err := ApplyTransitPlan(source, plan)
			if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want invalid input: %s", err, test.want)
			}
			if got := source.Sheets()[0].Value(3, 4); got != "99" {
				t.Fatalf("source changed despite error: %s", got)
			}
		})
	}
}

func TestTransitReadsTextPDFTable(t *testing.T) {
	text := strings.Join([]string{
		"ANGIOPHARM Счёт на оплату № 123 от 06.11.2026",
		fmt.Sprintf("%-4s%-9s%-33s%-12s%-9s%s", "№", "Арт.", "Наименование", "Единица", "Кол-во", "Цена"),
		fmt.Sprintf("%-4s%-9s%-33s%-12s%-9s%s", "1", "AA04", "Сыворотка с ниацинамидом", "шт.", "10", "15 780,50"),
		fmt.Sprintf("%-4s%-9s%s", "", "", "30 мл"),
		fmt.Sprintf("%-4s%-9s%-33s%-12s%-9s%s", "2", "CL23", "Гель 200 мл", "шт.", "2,5", "5 300,00"),
		"Всего наименований 2",
	}, "\n")
	rows, invoiceID, err := parseTransitPDFText(text, "invoice.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if invoiceID != "123:06.11.2026" || len(rows) != 2 || rows[0].name != "Сыворотка с ниацинамидом 30 мл" || rows[0].quantity != 10 ||
		rows[1].article != "CL23" || rows[1].quantity != 2.5 {
		t.Fatalf("invoice = %q, rows = %+v", invoiceID, rows)
	}
	if _, _, err := parseTransitPDFText(strings.Replace(text, "наименований 2", "наименований 3", 1), "invoice.pdf"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("mismatched count should be rejected, got %v", err)
	}
	withoutTotal := strings.Replace(text, "Всего наименований 2", "", 1)
	if _, _, err := parseTransitPDFText(strings.Replace(withoutTotal, "AA04", "    ", 1), "invoice.pdf"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("malformed item should be rejected even without a printed total, got %v", err)
	}
	if _, _, err := parseTransitPDFText(" \n\f", "scan.pdf"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("missing text layer should be rejected, got %v", err)
	}
}

func transitExcelFixture(t *testing.T, codec spreadsheet.Codec, name, title string, rows [][]any) TransitInvoice {
	t.Helper()
	data := append([][]any{{"Артикул", "Наименование", "Кол-во"}}, rows...)
	book, err := codec.(spreadsheet.TableCodec).NewTable("Счёт", []string{title}, data)
	if err != nil {
		t.Fatal(err)
	}
	body, err := book.Save()
	if err != nil {
		t.Fatal(err)
	}
	return TransitInvoice{Name: name, Content: body}
}

func newTransitSource() *fakeWorkbook {
	return newFakeWorkbook("1С", [][]string{
		{"ANGIOPHARM Тюмень"},
		{"Артикул", "Товар", "Остаток", "В пути", "Рекомендованный заказ", "Заказано по факту", "Комментарий"},
		{"AA04", "АН Сыворотка с ниацинамидом 30 мл", "2", "99", "8", "5", "сохранить"},
		{"AA04", "ЧЗ АН Сыворотка с ниацинамидом 30 мл", "3", "12", "4", "2", "текст"},
		{"CL23", "ЧЗ АН Гель 200 мл", "9", "8", "7", "6", "старый"},
		{"SM60", "АН Пробник", "1", "1"},
		{"", "Пенка 50 мл", "2", "4"},
		{"Итого", "", "17", "124"},
	})
}
