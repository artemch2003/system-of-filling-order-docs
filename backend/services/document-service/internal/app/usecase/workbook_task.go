package usecase

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"path"
	"strconv"
	"strings"
	"time"

	"order-fill/backend/services/document-service/internal/app/port"
	"order-fill/backend/services/document-service/internal/domain/brand"
	"order-fill/backend/services/document-service/internal/domain/north"
	"order-fill/backend/services/document-service/internal/domain/orderfill"
	"order-fill/backend/services/document-service/internal/domain/spreadsheet"
)

const (
	taskWarehouseBalance = "warehouse_balance"
	taskOfficeTransfer   = "office_transfer"
	taskTransitInvoices  = "transit_invoices"
)

type workbookTaskReport struct {
	Task workbookTask `json:"workbook_task"`
}

type workbookTask struct {
	Kind        string                          `json:"kind"`
	TyumenShare float64                         `json:"tyumen_share"`
	Balance     *orderfill.WarehouseBalancePlan `json:"balance,omitempty"`
	Transit     *orderfill.TransitPlan          `json:"transit,omitempty"`
}

func isWorkbookTask(kind string) bool {
	return kind == taskWarehouseBalance || kind == taskOfficeTransfer || kind == taskTransitInvoices
}

func workbookTaskReportKey(jobID string, inputs []port.MessageFile) string {
	for _, file := range inputs {
		if file.Role == port.RoleWorkbookReview && file.StorageKey != "" {
			return file.StorageKey
		}
	}
	return "jobs/" + jobID + "/report.json"
}

func (u *ProcessJob) saveWorkbookTask(ctx context.Context, jobID string, task workbookTask) (port.OutputFile, error) {
	content, err := json.Marshal(workbookTaskReport{Task: task})
	if err != nil {
		return port.OutputFile{}, fmt.Errorf("serialize workbook task: %w", err)
	}
	// Writing identical review content is safe when multiple workers handle one job.
	key := fmt.Sprintf("jobs/%s/reviews/%x.json", jobID, sha256.Sum256(content))
	const contentType = "application/json"
	if err := u.storage.Put(ctx, key, contentType, content); err != nil {
		return port.OutputFile{}, fmt.Errorf("store workbook task report: %w", err)
	}
	return port.OutputFile{
		ID: port.RoleWorkbookReview, Label: port.RoleWorkbookReview, Name: "report.json",
		ContentType: contentType, SizeBytes: int64(len(content)), StorageKey: key,
	}, nil
}

func (u *ProcessJob) processWorkbookTask(ctx context.Context, message port.JobMessage, progress *jobProgress) error {
	source, warehouse := workbookTaskInputs(message.Inputs)
	if source.StorageKey == "" {
		return workbookTaskError("загрузите исходную таблицу")
	}
	workbook, sourceDigest, err := u.loadTaskWorkbook(ctx, source)
	if err != nil {
		return err
	}
	task := workbookTask{Kind: message.Type}
	brandKey := "angiopharm"
	progress.Set(ctx, 0.4, "Сопоставляю позиции")
	if message.Type != taskTransitInvoices {
		if warehouse.StorageKey == "" {
			return workbookTaskError("загрузите две таблицы разных складов")
		}
		other, warehouseDigest, err := u.loadTaskWorkbook(ctx, warehouse)
		if err != nil {
			return err
		}
		if sourceDigest == warehouseDigest {
			return workbookTaskError("в оба поля загружена одна и та же таблица. Загрузите отдельную выгрузку каждого склада")
		}
		var plan orderfill.WarehouseBalancePlan
		if message.Type == taskOfficeTransfer {
			for _, input := range []struct {
				book spreadsheet.Workbook
				name string
			}{{workbook, source.Name}, {other, warehouse.Name}} {
				if key, _, _ := north.CityFromWorkbook(input.book, input.name); key != "tyumen" {
					return workbookTaskError("в файле «%s» должна быть таблица Тюмени. Проверьте город в таблице или её имени", input.name)
				}
			}
			plan, err = u.buildOfficeTransfer(ctx, message, workbook, other)
		} else {
			plan, err = orderfill.BuildWarehouseBalance(workbook, source.Name, other, warehouse.Name)
			task.TyumenShare = orderfill.WarehouseBalanceDefaultTyumenPercent
		}
		if err != nil {
			return err
		}
		task.Balance = &plan
		brandKey = plan.Brand
	} else {
		invoices := make([]orderfill.TransitInvoice, 0, len(message.Inputs))
		for _, file := range message.Inputs {
			if file.Role != port.RoleInvoice {
				continue
			}
			content, err := u.storage.Get(ctx, file.StorageKey)
			if err != nil {
				return fmt.Errorf("load invoice %q: %w", file.Name, err)
			}
			invoices = append(invoices, orderfill.TransitInvoice{Name: file.Name, Content: content})
		}
		plan, err := orderfill.BuildTransitPlan(ctx, u.codec, workbook, source.Name, invoices)
		if err != nil {
			return err
		}
		task.Transit = &plan
	}
	if err := u.jobs.SetIdentity(ctx, message.JobID, brandKey, "", u.now()); err != nil {
		return fmt.Errorf("save workbook task identity: %w", err)
	}
	review, err := u.saveWorkbookTask(ctx, message.JobID, task)
	if err != nil {
		return err
	}
	return u.jobs.SaveWorkbookResult(ctx, message.JobID, 0, []port.OutputFile{review})
}

func (u *ProcessJob) loadTaskWorkbook(ctx context.Context, file port.MessageFile) (spreadsheet.Workbook, [sha256.Size]byte, error) {
	raw, err := u.storage.Get(ctx, file.StorageKey)
	if err != nil {
		return nil, [sha256.Size]byte{}, fmt.Errorf("read input %s: %w", file.StorageKey, err)
	}
	book, err := u.decodeWorkbook(raw, file.Name, nil)
	return book, sha256.Sum256(raw), err
}

func (u *ProcessJob) buildOfficeTransfer(ctx context.Context, message port.JobMessage, office, warehouse spreadsheet.Workbook) (orderfill.WarehouseBalancePlan, error) {
	rule := brand.Rule(message.Brand)
	if message.Brand == "" || rule.Key != message.Brand {
		return orderfill.WarehouseBalancePlan{}, workbookTaskError("выберите бренд для перемещения")
	}
	if u.brands != nil {
		loaded, err := u.brands.Policy(ctx, message.Brand, "")
		if err != nil {
			return orderfill.WarehouseBalancePlan{}, fmt.Errorf("load transfer brand policy: %w", err)
		}
		rule = loaded
	}
	return orderfill.BuildOfficeTransfer(office, warehouse, message.OrderMonth, rule, orderfill.TyumenMergeOptions{
		Chz: chzMerger(u.match), MatchingMode: message.MatchingMode, Context: ctx,
	})
}

func workbookTaskInputs(files []port.MessageFile) (source, warehouse port.MessageFile) {
	for _, file := range files {
		switch file.Role {
		case port.RoleSource:
			source = file
		case port.RoleWarehouse:
			warehouse = file
		}
	}
	return source, warehouse
}

func (u *ProcessJob) finalizeWorkbookTask(ctx context.Context, message port.JobMessage) error {
	raw, err := u.storage.Get(ctx, workbookTaskReportKey(message.JobID, message.Inputs))
	if err != nil {
		return fmt.Errorf("load workbook task report: %w", err)
	}
	var report workbookTaskReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return fmt.Errorf("decode workbook task report: %w", err)
	}
	task := &report.Task
	if task.Kind != message.Type || (task.Kind != taskTransitInvoices && task.Balance == nil) || (task.Kind == taskTransitInvoices && task.Transit == nil) {
		return fmt.Errorf("workbook task report does not match job type %q", message.Type)
	}
	edits, err := indexWorkbookEdits(message.Edits)
	if err != nil {
		return err
	}
	tableCodec, ok := u.codec.(spreadsheet.TableCodec)
	if !ok {
		return fmt.Errorf("workbook codec does not support table generation")
	}
	var outputs []port.OutputFile
	outputPath := fmt.Sprintf("jobs/%s/outputs/%d/%s", message.JobID, message.FinalizeAttemptMicros, rand.Text())
	if task.Balance != nil {
		outputs, err = u.finalizeWarehouseBalance(ctx, outputPath, task, edits, tableCodec)
	} else {
		source, _ := workbookTaskInputs(message.Inputs)
		outputs, err = u.finalizeTransitInvoices(ctx, outputPath, task.Transit, source, edits, tableCodec)
	}
	if err != nil {
		return err
	}
	if err := u.jobs.CheckWorkbookFinalize(ctx, message.JobID, message.FinalizeAttemptMicros); err != nil {
		return err
	}
	review, err := u.saveWorkbookTask(ctx, message.JobID, *task)
	if err != nil {
		return err
	}
	return u.jobs.SaveWorkbookResult(ctx, message.JobID, message.FinalizeAttemptMicros, append(assignOutputIDs(outputs), review))
}

type workbookEditKey struct {
	row   string
	field string
}

type workbookEdits map[workbookEditKey]string

func indexWorkbookEdits(entries []port.MessageEdit) (workbookEdits, error) {
	edits := make(workbookEdits, len(entries))
	for _, edit := range entries {
		key := workbookEditKey{row: edit.Key, field: edit.Field}
		if _, ok := edits[key]; ok {
			return nil, workbookTaskError("позиция изменена несколько раз")
		}
		edits[key] = edit.Value
	}
	return edits, nil
}

func (edits workbookEdits) take(row, field string) (string, bool) {
	key := workbookEditKey{row: row, field: field}
	value, ok := edits[key]
	delete(edits, key)
	return value, ok
}

func (u *ProcessJob) finalizeWarehouseBalance(ctx context.Context, outputPath string, task *workbookTask, edits workbookEdits, codec spreadsheet.TableCodec) ([]port.OutputFile, error) {
	if task.Kind == taskWarehouseBalance {
		if raw, ok := edits.take("", "tyumen_share"); ok {
			share, err := strconv.ParseFloat(raw, 64)
			if err != nil || math.IsNaN(share) || share < 0 || share > 100 {
				return nil, workbookTaskError("доля Тюмени должна быть от 0 до 100%%")
			}
			task.TyumenShare = share
			for index := range task.Balance.Rows {
				row := &task.Balance.Rows[index]
				if row.Warning == "" && row.DeliveryStock != nil && row.TyumenStock != nil {
					row.Quantity = new(orderfill.WarehouseBalanceQuantity(*row.DeliveryStock, *row.TyumenStock, share))
				}
			}
		}
	}
	for index := range task.Balance.Rows {
		row := &task.Balance.Rows[index]
		if raw, ok := edits.take(row.Key, "quantity"); ok {
			if raw == "" {
				row.Quantity = nil
				continue
			}
			quantity, err := strconv.ParseFloat(raw, 64)
			if err != nil || math.IsNaN(quantity) || quantity != math.Trunc(quantity) || quantity < 0 || quantity > 1<<53-1 || (row.DeliveryStock != nil && quantity > *row.DeliveryStock) {
				return nil, workbookTaskError("для «%s» укажите целое количество от 0 до остатка Доставки", row.Name)
			}
			row.Quantity = &quantity
		}
	}
	if len(edits) > 0 {
		return nil, workbookTaskError("неизвестные строки или поля перемещения")
	}
	plan := *task.Balance
	title := "Между складами"
	headers := []string{"Артикул", "Название", "К перемещению", "Комментарий"}
	var rows [][]any
	var widths []int
	name := brand.Rule(plan.Brand).Label + " Доставка - Тюмень перемещение.xlsx"
	if task.Kind == taskOfficeTransfer {
		title = "Лист_1"
		headers = nil
		widths = []int{8, 8, 72, 14, 10, 22, 12, 12}
		date := u.now().In(time.FixedZone("Asia/Yekaterinburg", 5*60*60)).Format("02.01.2006")
		name = brand.Rule(plan.Brand).Label + " Заказ на перемещение Склад Тюмень - Офис Тюмень " + date + ".xlsx"
		var items [][]any
		for _, row := range plan.Rows {
			if row.Quantity != nil && *row.Quantity > 0 {
				items = append(items, []any{nil, len(items) + 1, row.Name, *row.Quantity, "шт"})
			}
		}
		if len(items) == 0 {
			return nil, workbookTaskError("нет позиций для перемещения")
		}
		rows = [][]any{
			nil, {nil, nil, "Заказ на перемещение от " + date}, nil, nil, nil,
			{nil, nil, "Отправитель:", "СКЛАД ДОСТАВКА", "Получатель:", "Склад Тюмень"},
			nil, nil, {nil, "№", "Товар", "Количество"},
		}
		rows = append(rows, items...)
		rows = append(rows, nil, []any{"Менеджер"})
	} else {
		rows = orderfill.WarehouseBalanceExportRows(plan)
	}
	buildTable := codec.NewTable
	if layout, ok := codec.(interface {
		NewTableWithWidths(string, []string, [][]any, []int) (spreadsheet.Workbook, error)
	}); ok && len(widths) > 0 {
		buildTable = func(title string, headers []string, rows [][]any) (spreadsheet.Workbook, error) {
			return layout.NewTableWithWidths(title, headers, rows, widths)
		}
	}
	book, err := buildTable(title, headers, rows)
	if err != nil {
		return nil, err
	}
	output, err := u.saveWorkbookAt(ctx, outputPath, book, name, "Скачать перемещение")
	if err != nil {
		return nil, err
	}
	return []port.OutputFile{output}, nil
}

func (u *ProcessJob) finalizeTransitInvoices(ctx context.Context, outputPath string, plan *orderfill.TransitPlan, source port.MessageFile, edits workbookEdits, codec spreadsheet.TableCodec) ([]port.OutputFile, error) {
	confirmed, _ := edits.take("", "confirm_unmatched")
	var missing [][]any
	for index := range plan.Rows {
		row := &plan.Rows[index]
		if raw, ok := edits.take(row.Key, "quantity"); ok {
			quantity, err := strconv.ParseFloat(raw, 64)
			if err != nil || math.IsNaN(quantity) || math.IsInf(quantity, 0) || quantity < 0 {
				return nil, workbookTaskError("проверьте количество для «%s»", row.Name)
			}
			row.Quantity = quantity
		}
		if raw, ok := edits.take(row.Key, "target_row"); ok {
			if raw == "" {
				row.TargetRow = nil
				row.Warning = "Строку таблицы нужно выбрать вручную."
			} else {
				target, err := strconv.Atoi(raw)
				if err != nil || target <= 0 {
					return nil, workbookTaskError("проверьте строку таблицы для «%s»", row.Name)
				}
				row.TargetRow = &target
				row.Warning = ""
			}
		}
		if row.TargetRow == nil {
			missing = append(missing, []any{row.Article, row.Name, row.Quantity, strings.Join(row.Files, "; "), row.Warning})
		}
	}
	if len(edits) > 0 {
		return nil, workbookTaskError("неизвестные строки или поля счёта")
	}
	if len(missing) > 0 && confirmed != "true" {
		return nil, workbookTaskError("подтвердите выгрузку без несопоставленных позиций")
	}
	book, err := u.loadWorkbook(ctx, source.StorageKey, nil)
	if err != nil {
		return nil, err
	}
	if err := orderfill.ApplyTransitPlan(book, *plan); err != nil {
		return nil, err
	}
	name := path.Base(source.Name)
	ext := path.Ext(name)
	outputExt := ".xlsx"
	if strings.EqualFold(ext, ".xlsm") {
		outputExt = ".xlsm"
	}
	output, err := u.saveWorkbookAt(ctx, outputPath, book, strings.TrimSuffix(name, ext)+" с товарами в пути"+outputExt, "Скачать таблицу")
	if err != nil {
		return nil, err
	}
	outputs := []port.OutputFile{output}
	if len(missing) > 0 {
		unmatched, err := codec.NewTable("Для проверки", []string{"Артикул", "Название", "Количество", "Счёт", "Комментарий"}, missing)
		if err != nil {
			return nil, err
		}
		output, err := u.saveWorkbookAt(ctx, outputPath, unmatched, "ANGIOPHARM несопоставленные товары в пути.xlsx", "Скачать несопоставленные")
		if err != nil {
			return nil, err
		}
		outputs = append(outputs, output)
	}
	return outputs, nil
}

func workbookTaskError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", orderfill.ErrInvalidInput, fmt.Sprintf(format, args...))
}
