// Package usecase contains the worker application logic: it orchestrates the
// domain engine, object storage and the job store without knowing about Redis,
// PostgreSQL, S3 or xlsx internals.
package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"order-fill/backend/services/document-service/internal/app/port"
	brandclient "order-fill/backend/services/document-service/internal/clients/brand"
	"order-fill/backend/services/document-service/internal/clients/calculation"
	"order-fill/backend/services/document-service/internal/domain/brand"
	"order-fill/backend/services/document-service/internal/domain/normalize"
	"order-fill/backend/services/document-service/internal/domain/orderfill"
	"order-fill/backend/services/document-service/internal/domain/preview"
	"order-fill/backend/services/document-service/internal/domain/spreadsheet"
)

const workbookContentType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

// ProcessJob runs one queue message end to end.
type ProcessJob struct {
	codec   spreadsheet.Codec
	storage port.ObjectStore
	jobs    port.JobStore
	reports port.ReportStore
	now     port.Clock
	logger  *slog.Logger
	metrics port.Metrics
	calc    calculation.Client
	match   orderfill.Matcher
	brands  brandclient.Client
}

func NewProcessJob(
	codec spreadsheet.Codec,
	storage port.ObjectStore,
	jobs port.JobStore,
	reports port.ReportStore,
	now port.Clock,
	logger *slog.Logger,
	metrics port.Metrics,
	calc calculation.Client,
	match orderfill.Matcher,
	brands brandclient.Client,
) *ProcessJob {
	return &ProcessJob{codec: codec, storage: storage, jobs: jobs, reports: reports, now: now, logger: logger, metrics: metrics, calc: calc, match: match, brands: brands}
}

// Handle processes a message and records the outcome on the job. A failure that
// the user caused is stored on the job and swallowed, because retrying it would
// not help; infrastructure failures are returned so the caller can retry.
func (u *ProcessJob) Handle(ctx context.Context, message port.JobMessage) error {
	startedAt := u.now()
	if message.JobID == "" {
		return fmt.Errorf("job id is required")
	}

	var err error
	switch message.Stage {
	case port.StageFinalize:
		err = u.finalize(ctx, message)
	default:
		err = u.process(ctx, message)
	}
	if errors.Is(err, port.ErrStaleJobStage) {
		return nil
	}
	if err == nil {
		duration := millisSince(startedAt, u.now())
		if u.metrics != nil {
			u.metrics.AddJobCompleted(duration)
		}
		u.logger.InfoContext(ctx, "document job completed",
			"service", "document-service",
			"job_id", message.JobID,
			"event", "job_completed",
			"duration_ms", duration,
			"error_code", "",
			"stage", message.Stage,
		)
		return nil
	}

	code := "processing_error"
	if errors.Is(err, orderfill.ErrInvalidInput) {
		code = "invalid_input"
	}
	duration := millisSince(startedAt, u.now())
	if u.metrics != nil {
		u.metrics.AddJobFailed(duration)
	}
	u.logger.ErrorContext(ctx, "document job failed",
		"service", "document-service",
		"job_id", message.JobID,
		"event", "job_failed",
		"duration_ms", duration,
		"error_code", code,
		"error", err,
	)
	if isWorkbookTask(message.Type) {
		if code != "invalid_input" {
			// Leave the stage active. A pending Redis message can retry it.
			return err
		}
		if message.Stage == port.StageFinalize {
			rejectErr := u.jobs.RejectWorkbookEdits(ctx, message.JobID, message.FinalizeAttemptMicros, userMessage(err))
			if rejectErr != nil && !errors.Is(rejectErr, port.ErrStaleJobStage) {
				return fmt.Errorf("return workbook task to review: %w", rejectErr)
			}
			return nil
		}
	}
	if markErr := u.jobs.MarkFailed(ctx, message.JobID, code, userMessage(err), u.now()); markErr != nil {
		return fmt.Errorf("mark job failed: %w (original error: %v)", markErr, err)
	}
	if code == "invalid_input" {
		return nil
	}
	return err
}

func (u *ProcessJob) process(ctx context.Context, message port.JobMessage) error {
	progress := newJobProgress(u.jobs, message.JobID, u.now)
	if err := u.jobs.MarkProcessing(ctx, message.JobID, u.now()); err != nil {
		return fmt.Errorf("mark job processing: %w", err)
	}
	progress.Set(ctx, 0.04, "Забираю файлы")
	if message.Type == "north_merge" {
		return u.processNorth(ctx, message, progress)
	}
	if message.Type == "table_recalculate" {
		return u.processTable(ctx, message, progress)
	}
	if isWorkbookTask(message.Type) {
		return u.processWorkbookTask(ctx, message, progress)
	}
	if message.Type != "order_fill" {
		return fmt.Errorf("%w: тип задачи %q пока не поддерживается сервисом", orderfill.ErrInvalidInput, message.Type)
	}

	sourceInput, warehouseInput, blankInputs, err := splitInputs(message.Inputs)
	if err != nil {
		return err
	}

	type loadedFile struct {
		workbook spreadsheet.Workbook
	}
	sourceLoaded := loadedFile{}
	warehouseLoaded := loadedFile{}
	blanksLoaded := make([]loadedFile, len(blankInputs))
	var sourceFrac, blankFrac float64
	var fracMu sync.Mutex
	publishLoad := func() {
		fracMu.Lock()
		src := sourceFrac
		blank := blankFrac
		fracMu.Unlock()
		messageText := "Читаю таблицу заказа"
		if src >= 0.999 && blank < 1 {
			messageText = "Читаю бланк"
		}
		progress.Set(ctx, 0.08+0.42*src+0.08*blank, messageText)
	}

	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() error {
		workbook, err := u.loadWorkbook(groupCtx, sourceInput.StorageKey, func(fraction float64) {
			fracMu.Lock()
			sourceFrac = fraction
			fracMu.Unlock()
			publishLoad()
		})
		if err != nil {
			return err
		}
		sourceLoaded.workbook = workbook
		if warehouseInput.StorageKey != "" {
			workbook, err = u.loadWorkbook(groupCtx, warehouseInput.StorageKey, nil)
			if err != nil {
				return err
			}
			warehouseLoaded.workbook = workbook
		}
		fracMu.Lock()
		sourceFrac = 1
		fracMu.Unlock()
		publishLoad()
		return nil
	})
	group.Go(func() error {
		inner, innerCtx := errgroup.WithContext(groupCtx)
		for index, blankInput := range blankInputs {
			inner.Go(func() error {
				workbook, err := u.loadWorkbook(innerCtx, blankInput.StorageKey, func(fraction float64) {
					fracMu.Lock()
					if fraction > blankFrac {
						blankFrac = fraction
					}
					fracMu.Unlock()
					publishLoad()
				})
				if err != nil {
					return err
				}
				blanksLoaded[index].workbook = workbook
				return nil
			})
		}
		if err := inner.Wait(); err != nil {
			return err
		}
		fracMu.Lock()
		blankFrac = 1
		fracMu.Unlock()
		publishLoad()
		return nil
	})
	if err := group.Wait(); err != nil {
		return err
	}

	progress.Set(ctx, 0.58, "Определяю бренд и месяц")
	blankName := ""
	if len(blankInputs) > 0 {
		blankName = blankInputs[0].Name
	}
	detectedBrand, orderMonth, rule, err := u.resolveIdentity(ctx, sourceLoaded.workbook, blankName)
	if err != nil {
		return err
	}
	for _, file := range blankInputs {
		if detectedBrand != "novacutan" && strings.HasSuffix(strings.ToLower(file.Name), ".xls") {
			return fmt.Errorf("%w: откройте бланк «%s» в Excel, сохраните его как .xlsx и загрузите снова", orderfill.ErrInvalidInput, file.Name)
		}
	}
	if err := u.jobs.SetIdentity(ctx, message.JobID, detectedBrand, orderMonth, u.now()); err != nil {
		return fmt.Errorf("save detected brand: %w", err)
	}
	if warehouseInput.StorageKey != "" {
		progress.Set(ctx, 0.59, "Объединяю офис и склад доставки")
		sourceLoaded.workbook, err = orderfill.MergeTyumenSources(sourceLoaded.workbook, warehouseLoaded.workbook, orderMonth, rule, orderfill.TyumenMergeOptions{Chz: chzMerger(u.match), MatchingMode: message.MatchingMode, Context: ctx})
		if err != nil {
			return err
		}
	}

	blankNames := make([]string, len(blankInputs))
	for index, blankInput := range blankInputs {
		blankNames[index] = blankInput.Name
	}
	plans, err := orderfill.PlanBlanks(detectedBrand, blankNames)
	if err != nil {
		return err
	}

	if detectedBrand == "christina" && len(plans) == 2 {
		groups := map[string]bool{}
		for _, plan := range plans {
			label := orderfill.LabelChristinaBlank(blanksLoaded[plan.Index].workbook, blankInputs[plan.Index].Name)
			if (label != "HOME" && label != "PROFF") || groups[label] {
				return fmt.Errorf("%w: загрузите по одному бланку HOME и PROFF", orderfill.ErrInvalidInput)
			}
			groups[label] = true
		}
	}
	outputs := make([]port.OutputFile, 0, len(blankInputs)+1)
	rows := make([]orderfill.ReportRow, 0)
	summary := orderfill.Summary{}

	for _, plan := range plans {
		progress.Set(ctx, 0.60, "Сверяю с бланком")
		result, err := orderfill.Fill(orderfill.FillCommand{
			Source: sourceLoaded.workbook, SourceFileName: sourceInput.Name,
			Blank:        blanksLoaded[plan.Index].workbook,
			OrderMonth:   orderMonth,
			Brand:        detectedBrand,
			BlankID:      plan.ID,
			BlankLabel:   plan.Label,
			MatchingMode: message.MatchingMode,
			Matcher:      u.match,
			Chz:          chzMerger(u.match),
			Adjuster:     u.calc,
			Recommender:  sourceRecommender(u.calc),
			Rule:         rule,
			Context:      ctx,
			OnProgress: func(fraction float64, text string) {
				progress.Set(ctx, 0.60+0.22*fraction, text)
			},
		})
		if err != nil {
			return err
		}
		orderfill.ApplyCompanyOrderProfile(
			blanksLoaded[plan.Index].workbook,
			detectedBrand,
			orderfill.CompanyOrderProfile{
				LegalName: message.OrderProfile.LegalName, Consignee: message.OrderProfile.Consignee,
				Address: message.OrderProfile.Address, ContactName: message.OrderProfile.ContactName,
				ContactPhone: message.OrderProfile.ContactPhone, Carrier: message.OrderProfile.Carrier,
				DeliveryPayer: message.OrderProfile.DeliveryPayer, DeliveryDestination: message.OrderProfile.DeliveryDestination,
				BrandTerms: companyBrandTerms(message.OrderProfile.BrandTerms),
			},
			u.now(),
		)
		if err := orderfill.RefreshBudgetData(blanksLoaded[plan.Index].workbook, rule, result.Rows); err != nil {
			return err
		}
		rows = append(rows, result.Rows...)
		summary = mergeSummary(summary, result.Summary)
	}

	progress.Set(ctx, 0.84, "Сохраняю файлы")
	saved := make([]port.OutputFile, len(blankInputs)+1)
	saveGroup, saveCtx := errgroup.WithContext(ctx)
	for index, blankInput := range blankInputs {
		saveGroup.Go(func() error {
			baseline, err := blanksLoaded[index].workbook.Save()
			if err != nil {
				return fmt.Errorf("save review blank: %w", err)
			}
			baselineKey := fmt.Sprintf("jobs/%s/review/%s", message.JobID, orderfill.BlankOutputFileName(blankInput.Name, ""))
			if err := u.storage.Put(saveCtx, baselineKey, workbookContentType, baseline); err != nil {
				return fmt.Errorf("store review blank: %w", err)
			}
			output, err := u.saveWorkbook(saveCtx, message.JobID, blanksLoaded[index].workbook, orderfill.BlankOutputFileName(blankInput.Name, ""), "Скачать заполненный бланк")
			if err != nil {
				return err
			}
			saved[index] = output
			return nil
		})
	}
	saveGroup.Go(func() error {
		output, err := u.saveWorkbook(saveCtx, message.JobID, sourceLoaded.workbook, orderfill.SourceOutputFileName(sourceInput.Name), "Скачать заполненную таблицу заказа")
		if err != nil {
			return err
		}
		saved[len(blankInputs)] = output
		return nil
	})
	if err := saveGroup.Wait(); err != nil {
		return err
	}
	outputs = append(outputs, assignOutputIDs(saved)...)

	progress.Set(ctx, 0.92, "Готовлю превью")
	workbooks := make([]spreadsheet.Workbook, len(blankInputs)+1)
	for index := range blankInputs {
		workbooks[index] = blanksLoaded[index].workbook
	}
	workbooks[len(blankInputs)] = sourceLoaded.workbook
	if err := u.writePreviews(ctx, message.JobID, outputs, workbooks); err != nil {
		return err
	}

	progress.Set(ctx, 0.95, "Сохраняю отчёт")
	if err := u.reports.Save(ctx, message.JobID, summary, rows, u.now()); err != nil {
		return fmt.Errorf("save report: %w", err)
	}
	if err := u.jobs.SaveResult(ctx, message.JobID, "needs_review", outputs, u.now()); err != nil {
		return fmt.Errorf("save job result: %w", err)
	}
	return nil
}

func companyBrandTerms(items []port.BrandTerms) []orderfill.CompanyBrandTerms {
	out := make([]orderfill.CompanyBrandTerms, 0, len(items))
	for _, item := range items {
		out = append(out, orderfill.CompanyBrandTerms{
			Brand: item.Brand, DealerName: item.DealerName, PaymentMethod: item.PaymentMethod,
			PaymentControl: item.PaymentControl, CustomerType: item.CustomerType,
			DiscountBasisPoints: item.DiscountBasisPoints, DiscountSet: item.DiscountSet,
		})
	}
	return out
}

func (u *ProcessJob) finalize(ctx context.Context, message port.JobMessage) error {
	if message.Type == "north_merge" {
		return u.finalizeNorth(ctx, message)
	}
	if isWorkbookTask(message.Type) {
		if err := u.jobs.CheckWorkbookFinalize(ctx, message.JobID, message.FinalizeAttemptMicros); err != nil {
			return fmt.Errorf("check workbook finalization: %w", err)
		}
		return u.finalizeWorkbookTask(ctx, message)
	}
	progress := newJobProgress(u.jobs, message.JobID, u.now)
	progress.Set(ctx, 0.1, "Готовлю файлы")
	summary, rows, err := u.reports.Load(ctx, message.JobID)
	if err != nil {
		return fmt.Errorf("load report: %w", err)
	}
	previousOutputs, err := u.jobs.Outputs(ctx, message.JobID)
	if err != nil {
		return fmt.Errorf("load job outputs: %w", err)
	}

	sourceInput, _, blankInputs, err := splitInputs(message.Inputs)
	if err != nil {
		return err
	}

	sourceWorkbook, err := u.loadStoredOutput(ctx, previousOutputs, orderfill.SourceOutputFileName(sourceInput.Name), nil)
	if err != nil {
		return err
	}

	edits := make([]orderfill.ManualEdit, 0, len(message.Edits))
	for _, edit := range message.Edits {
		edits = append(edits, orderfill.ManualEdit{Key: edit.Key, Value: edit.Value, Comment: edit.Comment})
	}

	detectedBrand := message.Brand
	var rule brand.RuleConfig
	if detectedBrand != "" && u.brands != nil {
		loaded, err := u.brands.Policy(ctx, detectedBrand, "")
		if err != nil {
			return fmt.Errorf("brand policy: %w", err)
		}
		rule = loaded
	}

	pricingByKey := map[string]orderfill.BudgetPricing{}
	if !message.ReplaceBudgetPricing {
		for _, row := range rows {
			if row.AgreedPricing != nil {
				pricingByKey[row.Key] = *row.AgreedPricing
			}
		}
	}
	for _, entry := range message.BudgetPricing {
		pricingByKey[entry.RowKey] = entry
	}
	effectivePricing := make([]orderfill.BudgetPricing, 0, len(pricingByKey))
	for _, row := range rows {
		if entry, ok := pricingByKey[row.Key]; ok {
			effectivePricing = append(effectivePricing, entry)
		}
	}
	outputs := make([]port.OutputFile, 0, len(blankInputs)+1)
	workbooks := make([]spreadsheet.Workbook, 0, len(blankInputs)+1)
	for index, blankInput := range blankInputs {
		progress.Set(ctx, 0.25+0.4*float64(index)/float64(max(len(blankInputs), 1)), "Вношу правки в бланк")
		name := orderfill.BlankOutputFileName(blankInput.Name, "")
		blankWorkbook, err := u.loadWorkbook(ctx, fmt.Sprintf("jobs/%s/review/%s", message.JobID, name), nil)
		fromBaseline := err == nil
		if err != nil {
			blankWorkbook, err = u.loadStoredOutput(ctx, previousOutputs, name, nil)
		}
		if err != nil {
			return err
		}
		brandKey := detectedBrand
		blankRule := rule
		if brandKey == "" {
			detected, _, detectedRule, detectErr := u.resolveIdentity(ctx, sourceWorkbook, blankInput.Name)
			if detectErr != nil {
				return detectErr
			}
			brandKey = detected
			blankRule = detectedRule
		}

		if fromBaseline {
			detection, err := orderfill.DetectOrderBlank(blankWorkbook, blankRule)
			if err != nil {
				return err
			}
			for _, row := range rowsForBlank(rows, blankID(index)) {
				if row.BlankRow <= detection.HeaderRow || row.BlankQuantityColumn <= 0 {
					continue
				}
				if row.Inserted == nil {
					detection.Sheet.ClearValue(row.BlankRow, row.BlankQuantityColumn)
				} else {
					detection.Sheet.SetNumber(row.BlankRow, row.BlankQuantityColumn, *row.Inserted)
				}
			}
		}
		if err := orderfill.ApplyFinalEdits(orderfill.FinalizeCommand{
			Source:             sourceWorkbook,
			Blank:              blankWorkbook,
			Rows:               rowsForBlank(rows, blankID(index)),
			Edits:              edits,
			Brand:              brandKey,
			Rule:               blankRule,
			IncludeBlankStocks: false,
		}); err != nil {
			return err
		}

		detection, err := orderfill.DetectOrderBlank(blankWorkbook, blankRule)
		if err != nil {
			return err
		}
		if err := orderfill.ApplyBudgetPricing(detection.Sheet, detection.HeaderRow, brandKey, rowsForBlank(rows, blankID(index)), effectivePricing); err != nil {
			return err
		}
		orderfill.RefreshBudgetCaches(detection.Sheet)
		if message.IncludeBlankStocks {
			if err := orderfill.AddOrderBlankStocks(blankWorkbook, rowsForBlank(rows, blankID(index)), blankRule, brandKey); err != nil {
				return err
			}
		}

		agreed := map[string]*orderfill.BudgetPricing{}
		for _, entry := range effectivePricing {
			agreed[entry.RowKey] = new(entry)
		}
		for i := range rows {
			row := &rows[i]
			if row.BlankID != blankID(index) || row.BlankQuantityColumn <= 0 {
				continue
			}
			qty, ok := normalize.ParseNumber(detection.Sheet.Value(row.BlankRow, row.BlankQuantityColumn))
			row.Inserted = nil
			if ok && qty > 0 {
				row.Inserted = new(qty)
			}
			row.AgreedPricing = agreed[row.Key]
		}
		output, err := u.saveWorkbook(ctx, message.JobID, blankWorkbook, name, "Скачать заполненный бланк")
		if err != nil {
			return err
		}
		outputs = append(outputs, output)
		workbooks = append(workbooks, blankWorkbook)
	}

	progress.Set(ctx, 0.85, "Сохраняю файлы")
	sourceOutput, err := u.saveWorkbook(ctx, message.JobID, sourceWorkbook, orderfill.SourceOutputFileName(sourceInput.Name), "Скачать заполненную таблицу заказа")
	if err != nil {
		return err
	}
	outputs = append(outputs, sourceOutput)
	workbooks = append(workbooks, sourceWorkbook)
	outputs = assignOutputIDs(outputs)

	progress.Set(ctx, 0.9, "Готовлю превью")
	if err := u.writePreviews(ctx, message.JobID, outputs, workbooks); err != nil {
		return err
	}

	sourceDetection, err := orderfill.DetectSourceColumns(sourceWorkbook)
	if err != nil {
		return err
	}
	for i := range rows {
		row := &rows[i]
		if row.SourceRow == nil {
			continue
		}
		raw := sourceDetection.Sheet.Value(*row.SourceRow, sourceDetection.Columns[orderfill.ColumnOrderedFact])
		fact, ok := normalize.ParseNumber(raw)
		row.HasOrderedFact = strings.TrimSpace(raw) != "" && ok
		row.OrderedFact = nil
		if row.HasOrderedFact {
			row.OrderedFact = new(fact)
		}
		row.SourceComment = sourceDetection.Sheet.Value(*row.SourceRow, sourceDetection.Columns[orderfill.ColumnComment])
	}
	summary.IncludeBlankStocks = message.IncludeBlankStocks
	if err := u.reports.Save(ctx, message.JobID, summary, rows, u.now()); err != nil {
		return fmt.Errorf("save report: %w", err)
	}
	if err := u.jobs.SaveResult(ctx, message.JobID, "completed", outputs, u.now()); err != nil {
		return fmt.Errorf("save job result: %w", err)
	}
	return nil
}

func (u *ProcessJob) loadWorkbook(ctx context.Context, key string, report func(float64)) (spreadsheet.Workbook, error) {
	content, err := u.storage.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("read input %s: %w", key, err)
	}
	return u.decodeWorkbook(content, key, report)
}

func (u *ProcessJob) decodeWorkbook(content []byte, key string, report func(float64)) (spreadsheet.Workbook, error) {
	if strings.HasSuffix(strings.ToLower(key), ".xls") {
		workbook, err := spreadsheet.LoadInput(u.codec, content, key)
		if err != nil {
			return nil, fmt.Errorf("%w: не удалось открыть таблицу в формате XLS. Проверьте, что файл читается в Excel", orderfill.ErrInvalidInput)
		}
		if report != nil {
			report(1)
		}
		return workbook, nil
	}
	if loader, ok := u.codec.(spreadsheet.ProgressCodec); ok {
		workbook, err := loader.LoadWithProgress(content, report)
		if err != nil {
			return nil, fmt.Errorf("%w: не получилось открыть Excel-файл. Проверьте, что это .xlsx или .xlsm и файл не повреждён", orderfill.ErrInvalidInput)
		}
		return workbook, nil
	}
	workbook, err := u.codec.Load(content)
	if err != nil {
		return nil, fmt.Errorf("%w: не получилось открыть Excel-файл. Проверьте, что это .xlsx или .xlsm и файл не повреждён", orderfill.ErrInvalidInput)
	}
	if report != nil {
		report(1)
	}
	return workbook, nil
}

func (u *ProcessJob) loadStoredOutput(ctx context.Context, outputs []port.OutputFile, name string, report func(float64)) (spreadsheet.Workbook, error) {
	for _, output := range outputs {
		if output.Name == name {
			return u.loadWorkbook(ctx, output.StorageKey, report)
		}
	}
	return nil, fmt.Errorf("generated file %q was not found for finalization", name)
}

func (u *ProcessJob) writePreviews(ctx context.Context, jobID string, outputs []port.OutputFile, workbooks []spreadsheet.Workbook) error {
	if len(outputs) != len(workbooks) {
		return fmt.Errorf("preview: %d outputs and %d workbooks", len(outputs), len(workbooks))
	}
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for index := range outputs {
		output := outputs[index]
		workbook := workbooks[index]
		group.Go(func() error {
			return u.writePreview(groupCtx, jobID, output.ID, workbook)
		})
	}
	return group.Wait()
}

func (u *ProcessJob) writePreview(ctx context.Context, jobID string, fileID string, workbook spreadsheet.Workbook) error {
	objects, err := preview.Encode(preview.Capture(workbook))
	if err != nil {
		return fmt.Errorf("encode preview %s: %w", fileID, err)
	}
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(8)
	for _, object := range objects {
		group.Go(func() error {
			key := fmt.Sprintf("jobs/%s/preview/%s/%s", jobID, fileID, object.Name)
			if err := u.storage.Put(groupCtx, key, object.ContentType, object.Content); err != nil {
				return fmt.Errorf("store preview %s: %w", key, err)
			}
			return nil
		})
	}
	return group.Wait()
}

func (u *ProcessJob) saveWorkbook(ctx context.Context, jobID string, workbook spreadsheet.Workbook, name string, label string) (port.OutputFile, error) {
	return u.saveWorkbookAt(ctx, "jobs/"+jobID+"/outputs", workbook, name, label)
}

func (u *ProcessJob) saveWorkbookAt(ctx context.Context, directory string, workbook spreadsheet.Workbook, name string, label string) (port.OutputFile, error) {
	content, err := workbook.Save()
	if err != nil {
		return port.OutputFile{}, fmt.Errorf("serialize %s: %w", name, err)
	}
	key := directory + "/" + name
	contentType := workbookContentType
	if strings.HasSuffix(strings.ToLower(name), ".xlsm") {
		contentType = "application/vnd.ms-excel.sheet.macroEnabled.12"
	}
	if err := u.storage.Put(ctx, key, contentType, content); err != nil {
		return port.OutputFile{}, fmt.Errorf("store %s: %w", name, err)
	}
	return port.OutputFile{
		Label:       label,
		Name:        name,
		ContentType: contentType,
		SizeBytes:   int64(len(content)),
		StorageKey:  key,
	}, nil
}

// assignOutputIDs gives every generated file a short, URL-safe identifier so it
// can be addressed by the download endpoint. Storage keys contain slashes and
// Cyrillic characters and are unsuitable as path segments.
func assignOutputIDs(outputs []port.OutputFile) []port.OutputFile {
	for index := range outputs {
		outputs[index].ID = fmt.Sprintf("output-%d", index+1)
	}
	return outputs
}

func (u *ProcessJob) resolveIdentity(ctx context.Context, workbook spreadsheet.Workbook, blankName string) (string, string, brand.RuleConfig, error) {
	orderMonth, _, err := orderfill.InferOrderMonth(workbook)
	if err != nil {
		return "", "", brand.RuleConfig{}, err
	}
	group, err := orderfill.NomenclatureGroup(workbook)
	if err != nil {
		return "", "", brand.RuleConfig{}, err
	}
	if u.brands == nil {
		return "", "", brand.RuleConfig{}, fmt.Errorf("brand-service is required")
	}
	detected, variant, err := u.brands.Detect(ctx, group, blankName)
	if err != nil {
		return "", "", brand.RuleConfig{}, err
	}
	if detected == "" {
		return "", "", brand.RuleConfig{}, fmt.Errorf("%w: не узнали бренд «%s». Проверьте отбор номенклатуры в выгрузке 1С", orderfill.ErrInvalidInput, group)
	}
	rule, err := u.brands.Policy(ctx, detected, variant)
	if err != nil {
		return "", "", brand.RuleConfig{}, err
	}
	return detected, orderMonth, rule, nil
}

func splitInputs(inputs []port.MessageFile) (port.MessageFile, port.MessageFile, []port.MessageFile, error) {
	var source port.MessageFile
	var warehouse port.MessageFile
	blanks := make([]port.MessageFile, 0, len(inputs))
	for _, input := range inputs {
		switch input.Role {
		case port.RoleSource:
			source = input
		case port.RoleWarehouse:
			warehouse = input
		case port.RoleBlank:
			blanks = append(blanks, input)
		}
	}
	if source.StorageKey == "" {
		return port.MessageFile{}, port.MessageFile{}, nil, fmt.Errorf("%w: не хватает таблицы продаж из 1С. Загрузите её в первое поле", orderfill.ErrInvalidInput)
	}
	if len(blanks) == 0 {
		return port.MessageFile{}, port.MessageFile{}, nil, fmt.Errorf("%w: не хватает бланка поставщика. Загрузите бланк заказа", orderfill.ErrInvalidInput)
	}
	return source, warehouse, blanks, nil
}

// blankID is stable across the process and finalize stages because the queue
// message keeps the blank order the user uploaded.
func blankID(index int) string {
	return fmt.Sprintf("blank-%d", index+1)
}

func rowsForBlank(rows []orderfill.ReportRow, id string) []orderfill.ReportRow {
	filtered := make([]orderfill.ReportRow, 0, len(rows))
	for _, row := range rows {
		if row.BlankID == id {
			filtered = append(filtered, row)
		}
	}
	return filtered
}

func mergeSummary(accumulated orderfill.Summary, next orderfill.Summary) orderfill.Summary {
	if accumulated.Brand == "" {
		merged := next
		return merged
	}
	accumulated.Filled += next.Filled
	accumulated.LeftBlank += next.LeftBlank
	accumulated.Suspicious += next.Suspicious
	accumulated.Unmatched += next.Unmatched
	accumulated.Duplicates += next.Duplicates
	accumulated.NotInBlank += next.NotInBlank
	accumulated.BlankDuplicateArticles += next.BlankDuplicateArticles
	return accumulated
}

func userMessage(err error) string {
	if errors.Is(err, orderfill.ErrInvalidInput) {
		message := err.Error()
		sentinel := orderfill.ErrInvalidInput.Error()
		if idx := strings.Index(message, sentinel); idx >= 0 {
			rest := message[idx+len(sentinel):]
			rest = strings.TrimPrefix(rest, ": ")
			if rest != "" {
				return rest
			}
		}
		return message
	}
	return "Не удалось обработать файлы. Попробуйте еще раз или обратитесь в поддержку."
}

func chzMerger(m orderfill.Matcher) orderfill.ChzMerger {
	c, _ := m.(orderfill.ChzMerger)
	return c
}

func sourceRecommender(c calculation.Client) orderfill.SourceRecommender {
	if c == nil {
		return nil
	}
	return c
}

func millisSince(start time.Time, end time.Time) int64 {
	if end.Before(start) {
		return 0
	}
	return end.Sub(start).Milliseconds()
}
