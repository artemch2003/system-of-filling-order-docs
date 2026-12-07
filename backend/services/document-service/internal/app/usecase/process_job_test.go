package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"order-fill/backend/services/document-service/internal/adapter/outbound/xlsx"
	"order-fill/backend/services/document-service/internal/app/port"
	"order-fill/backend/services/document-service/internal/clients/calculation"
	"order-fill/backend/services/document-service/internal/domain/brand"
	"order-fill/backend/services/document-service/internal/domain/north"
	"order-fill/backend/services/document-service/internal/domain/orderfill"
	"order-fill/backend/services/document-service/internal/domain/preview"
	"order-fill/backend/services/document-service/internal/domain/spreadsheet"
)

type identityBrand struct{ key string }

func (f identityBrand) Detect(_ context.Context, group, _ string) (string, string, error) {
	if f.key != "" {
		return f.key, "", nil
	}
	key, ok := brand.KeyFromNomenclatureGroup(group)
	if !ok {
		return "", "", nil
	}
	return key, "", nil
}

func (f identityBrand) Policy(_ context.Context, key, _ string) (brand.RuleConfig, error) {
	return brand.Rule(key), nil
}

type exactJobMatcher struct{}

type recordingMatcher struct{ mode string }

func (m *recordingMatcher) Match(ctx context.Context, blank, source []orderfill.MatchItem, opts orderfill.MatchOptions) ([]orderfill.MatchResult, error) {
	m.mode = opts.Mode
	return exactJobMatcher{}.Match(ctx, blank, source, opts)
}

func (exactJobMatcher) Match(_ context.Context, blank, source []orderfill.MatchItem, _ orderfill.MatchOptions) ([]orderfill.MatchResult, error) {
	byArticle := map[string]orderfill.MatchItem{}
	for _, item := range source {
		byArticle[item.Article] = item
	}
	out := make([]orderfill.MatchResult, 0, len(blank))
	for _, item := range blank {
		src, ok := byArticle[item.Article]
		if !ok {
			out = append(out, orderfill.MatchResult{BlankID: item.ID, Category: orderfill.CategoryNotInSource})
			continue
		}
		out = append(out, orderfill.MatchResult{BlankID: item.ID, SourceID: src.ID, Category: orderfill.CategoryToOrder, Score: 1})
	}
	return out, nil
}

// The fakes below stand in for MinIO, PostgreSQL and the xlsx adapter so the
// orchestration can be tested without any infrastructure.

type fakeSheet struct {
	name  string
	cells map[[2]int]string
}

func (s *fakeSheet) Name() string { return s.name }

func (s *fakeSheet) Bounds() spreadsheet.Bounds {
	bounds := spreadsheet.Bounds{}
	for reference := range s.cells {
		bounds.MaxRow = max(bounds.MaxRow, reference[0])
		bounds.MaxColumn = max(bounds.MaxColumn, reference[1])
	}
	return bounds
}

func (s *fakeSheet) Value(row int, column int) string { return s.cells[[2]int{row, column}] }

func (s *fakeSheet) SetNumber(row int, column int, value float64) {
	s.cells[[2]int{row, column}] = strconv.FormatFloat(value, 'f', -1, 64)
}

func (s *fakeSheet) ClearValue(row int, column int) { delete(s.cells, [2]int{row, column}) }

func (s *fakeSheet) SetText(row int, column int, value string) {
	if value == "" {
		delete(s.cells, [2]int{row, column})
		return
	}
	s.cells[[2]int{row, column}] = value
}

func (s *fakeSheet) DeleteRows(rows []int) {
	removed := map[int]bool{}
	for _, row := range rows {
		removed[row] = true
	}
	moved := map[[2]int]string{}
	for reference, value := range s.cells {
		if removed[reference[0]] {
			continue
		}
		above := 0
		for _, row := range rows {
			if row < reference[0] {
				above++
			}
		}
		moved[[2]int{reference[0] - above, reference[1]}] = value
	}
	s.cells = moved
}

type fakeWorkbook struct {
	sheet *fakeSheet
	saved []byte
}

func (w *fakeWorkbook) Sheets() []spreadsheet.Sheet { return []spreadsheet.Sheet{w.sheet} }

func (w *fakeWorkbook) Sheet(name string) (spreadsheet.Sheet, bool) {
	if w.sheet.name == name {
		return w.sheet, true
	}
	return nil, false
}

func (w *fakeWorkbook) Save() ([]byte, error) { return w.saved, nil }

type fakeCodec struct {
	grids map[string][][]string
}

func (c fakeCodec) Load(content []byte) (spreadsheet.Workbook, error) {
	grid, ok := c.grids[string(content)]
	if !ok {
		return nil, errors.New("unknown workbook")
	}
	sheet := &fakeSheet{name: "Лист1", cells: map[[2]int]string{}}
	for rowIndex, row := range grid {
		for columnIndex, value := range row {
			if value != "" {
				sheet.cells[[2]int{rowIndex + 1, columnIndex + 1}] = value
			}
		}
	}
	return &fakeWorkbook{sheet: sheet, saved: content}, nil
}

type fakeStorage struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (s *fakeStorage) Get(_ context.Context, key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	content, ok := s.objects[key]
	if !ok {
		return nil, errors.New("missing object " + key)
	}
	return content, nil
}

func (s *fakeStorage) Put(_ context.Context, key string, _ string, content []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[key] = content
	return nil
}

type fakeJobStore struct {
	mu         sync.Mutex
	statuses   []string
	outputs    []port.OutputFile
	failCode   string
	failText   string
	progress   []progressNote
	brand      string
	orderMonth string
	beginErr   error
	checkErr   error
	rejectErr  error
}

type progressNote struct {
	fraction float64
	message  string
}

func (s *fakeJobStore) MarkProcessing(context.Context, string, time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statuses = append(s.statuses, "processing")
	return s.beginErr
}

func (s *fakeJobStore) CheckWorkbookFinalize(context.Context, string, int64) error {
	return s.checkErr
}

func (s *fakeJobStore) RejectWorkbookEdits(_ context.Context, _ string, _ int64, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statuses = append(s.statuses, "needs_review")
	s.failText = message
	return s.rejectErr
}

func (s *fakeJobStore) SaveWorkbookResult(ctx context.Context, jobID string, attempt int64, outputs []port.OutputFile) error {
	status := "needs_review"
	if attempt != 0 {
		status = "completed"
	}
	return s.SaveResult(ctx, jobID, status, outputs, time.Time{})
}

func (s *fakeJobStore) MarkFailed(_ context.Context, _ string, code string, message string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statuses = append(s.statuses, "failed")
	s.failCode = code
	s.failText = message
	return nil
}

func (s *fakeJobStore) SetIdentity(_ context.Context, _ string, brand string, orderMonth string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.brand = brand
	s.orderMonth = orderMonth
	return nil
}

func (s *fakeJobStore) SaveResult(_ context.Context, _ string, status string, outputs []port.OutputFile, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statuses = append(s.statuses, status)
	s.outputs = outputs
	return nil
}

func (s *fakeJobStore) SetProgress(_ context.Context, _ string, fraction float64, message string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.progress = append(s.progress, progressNote{fraction: fraction, message: message})
	return nil
}

func (s *fakeJobStore) Outputs(context.Context, string) ([]port.OutputFile, error) {
	return s.outputs, nil
}

type fakeReportStore struct {
	summary orderfill.Summary
	rows    []orderfill.ReportRow
	saved   int
}

func (s *fakeReportStore) Save(_ context.Context, _ string, summary orderfill.Summary, rows []orderfill.ReportRow, _ time.Time) error {
	s.summary = summary
	s.rows = rows
	s.saved++
	return nil
}

func (s *fakeReportStore) Load(context.Context, string) (orderfill.Summary, []orderfill.ReportRow, error) {
	return s.summary, s.rows, nil
}

func testGrids() map[string][][]string {
	return map[string][][]string{
		"source": {
			{"Период: 01.08.2025 - 31.07.2026", "", `Номенклатура В группе "Ангиофарм " И`},
			{"Прошлый период: 01.08.2025 - 31.10.2025"},
			{"Артикул", "Товар", "Рекомендуемый заказ", "Остаток", "В пути", "Заказано по факту", "Комментарий"},
			{"A100", "Крем для лица 50 мл", "10", "0", "0", "", ""},
		},
		"blank": {
			{"Артикул", "Наименование", "Объем", "Кол-во", "Шт. в коробке"},
			{"A100", "Крем для лица", "50 мл", "", "3"},
		},
	}
}

func newProcessor(storage *fakeStorage, jobs *fakeJobStore, reports *fakeReportStore) *ProcessJob {
	now := func() time.Time { return time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC) }
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewProcessJob(fakeCodec{grids: testGrids()}, storage, jobs, reports, now, logger, nil, nil, exactJobMatcher{}, identityBrand{})
}

func processMessage() port.JobMessage {
	return port.JobMessage{
		JobID:      "job-1",
		Type:       "order_fill",
		Stage:      port.StageProcess,
		Brand:      "angiopharm",
		OrderMonth: "2026-09",
		Inputs: []port.MessageFile{
			{Role: port.RoleSource, Name: "Заказ.xlsx", StorageKey: "jobs/job-1/inputs/0-source.xlsx"},
			{Role: port.RoleBlank, Name: "Бланк.xlsx", StorageKey: "jobs/job-1/inputs/1-blank.xlsx"},
		},
	}
}

func TestSplitInputsKeepsOptionalWarehouse(t *testing.T) {
	inputs := []port.MessageFile{
		{Role: port.RoleSource, Name: "Офис.xlsx", StorageKey: "source"},
		{Role: port.RoleWarehouse, Name: "Склад.xlsx", StorageKey: "warehouse"},
		{Role: port.RoleBlank, Name: "Бланк.xlsx", StorageKey: "blank"},
	}

	source, warehouse, blanks, err := splitInputs(inputs)
	if err != nil {
		t.Fatalf("split inputs: %v", err)
	}
	if source.StorageKey != "source" || warehouse.StorageKey != "warehouse" {
		t.Fatalf("unexpected source roles: source=%q warehouse=%q", source.StorageKey, warehouse.StorageKey)
	}
	if len(blanks) != 1 || blanks[0].StorageKey != "blank" {
		t.Fatalf("unexpected blanks: %#v", blanks)
	}
}

func newStorageWithInputs() *fakeStorage {
	return &fakeStorage{objects: map[string][]byte{
		"jobs/job-1/inputs/0-source.xlsx": []byte("source"),
		"jobs/job-1/inputs/1-blank.xlsx":  []byte("blank"),
	}}
}

func TestProcessJobFillsTheBlankAndPublishesTheReport(t *testing.T) {
	storage := newStorageWithInputs()
	jobs := &fakeJobStore{}
	reports := &fakeReportStore{}

	if err := newProcessor(storage, jobs, reports).Handle(context.Background(), processMessage()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got := jobs.statuses; len(got) != 2 || got[0] != "processing" || got[1] != "needs_review" {
		t.Fatalf("unexpected status transitions %v", got)
	}
	if len(jobs.outputs) != 2 {
		t.Fatalf("expected a filled blank and a filled source, got %d outputs", len(jobs.outputs))
	}
	if jobs.outputs[0].ID != "output-1" || jobs.outputs[1].ID != "output-2" {
		t.Fatalf("outputs need URL safe identifiers, got %q and %q", jobs.outputs[0].ID, jobs.outputs[1].ID)
	}
	if jobs.outputs[0].Name != "Бланк заполненный.xlsx" {
		t.Fatalf("unexpected output name %q", jobs.outputs[0].Name)
	}
	if _, stored := storage.objects[jobs.outputs[0].StorageKey]; !stored {
		t.Fatal("the generated blank must be written to object storage")
	}
	if reports.saved != 1 || len(reports.rows) == 0 {
		t.Fatalf("expected the report to be stored once with rows, got %d saves", reports.saved)
	}
	if reports.summary.Filled != 1 {
		t.Fatalf("expected one filled position, got %d", reports.summary.Filled)
	}
	if jobs.brand != "angiopharm" || jobs.orderMonth != "2026-09" {
		t.Fatalf("expected inferred identity angiopharm/2026-09, got %q/%q", jobs.brand, jobs.orderMonth)
	}
	if _, stored := storage.objects[preview.MetaKey("job-1", "output-1")]; !stored {
		t.Fatal("fill must write a grid preview so the browser never parses xlsx")
	}
	if _, stored := storage.objects[preview.ChunkKey("job-1", "output-1", 0, 0)]; !stored {
		t.Fatal("fill must write at least one preview chunk")
	}

	if len(jobs.progress) == 0 {
		t.Fatal("the worker must publish progress while the job is running")
	}
	var last float64
	for _, note := range jobs.progress {
		if note.fraction+1e-9 < last {
			t.Fatalf("progress went backwards: %v -> %v", last, note.fraction)
		}
		last = note.fraction
		if note.message == "" {
			t.Fatal("every progress update needs a user-facing message")
		}
	}
}

func TestProcessJobPassesMatchingModeToMatcher(t *testing.T) {
	storage := newStorageWithInputs()
	jobs := &fakeJobStore{}
	now := func() time.Time { return time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC) }
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	matcher := &recordingMatcher{}
	processor := NewProcessJob(fakeCodec{grids: testGrids()}, storage, jobs, &fakeReportStore{}, now, logger, nil, nil, matcher, identityBrand{})
	message := processMessage()
	message.MatchingMode = "smart"
	if err := processor.Handle(t.Context(), message); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if matcher.mode != "smart" {
		t.Fatalf("matcher mode = %q", matcher.mode)
	}
}

func TestProcessJobTakesBrandFromBrandService(t *testing.T) {
	storage := newStorageWithInputs()
	jobs := &fakeJobStore{}
	now := func() time.Time { return time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC) }
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	processor := NewProcessJob(fakeCodec{grids: testGrids()}, storage, jobs, &fakeReportStore{}, now, logger, nil, nil, exactJobMatcher{}, identityBrand{key: "klapp"})
	if err := processor.Handle(t.Context(), processMessage()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if jobs.brand != "klapp" {
		t.Fatalf("brand-service must own identity, got %q", jobs.brand)
	}
}

func TestProcessJobRecordsUserFacingFailureWithoutRetrying(t *testing.T) {
	storage := newStorageWithInputs()
	jobs := &fakeJobStore{}
	grids := testGrids()
	grids["source"] = [][]string{
		{"Период: 01.08.2025 - 31.07.2026"},
		{"Прошлый период: 01.08.2025 - 31.10.2025"},
		{"Артикул", "Товар", "Рекомендуемый заказ", "Остаток", "В пути", "Заказано по факту", "Комментарий"},
		{"A100", "Крем для лица 50 мл", "10", "0", "0", "", ""},
	}
	now := func() time.Time { return time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC) }
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	processor := NewProcessJob(fakeCodec{grids: grids}, storage, jobs, &fakeReportStore{}, now, logger, nil, nil, exactJobMatcher{}, identityBrand{})

	err := processor.Handle(context.Background(), processMessage())
	if err != nil {
		t.Fatalf("a user error must not be returned for retry, got %v", err)
	}
	if jobs.failCode != "invalid_input" {
		t.Fatalf("expected an invalid_input failure, got %q", jobs.failCode)
	}
	if jobs.failText == "" {
		t.Fatal("the user needs an explanation of what to fix")
	}
}

func TestWorkbookTaskConsumesStaleStagesAndRetriesInfrastructureErrors(t *testing.T) {
	tests := []struct {
		name        string
		stage       port.Stage
		beginErr    error
		checkErr    error
		wantErrPart string
	}{
		{name: "settled process", stage: port.StageProcess, beginErr: port.ErrStaleJobStage},
		{name: "settled finalize", stage: port.StageFinalize, checkErr: port.ErrStaleJobStage},
		{name: "report storage unavailable", stage: port.StageFinalize, wantErrPart: "load workbook task report"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			storage := &fakeStorage{objects: map[string][]byte{}}
			jobs := &fakeJobStore{beginErr: test.beginErr, checkErr: test.checkErr}
			processor := newProcessor(storage, jobs, &fakeReportStore{})
			err := processor.Handle(t.Context(), port.JobMessage{
				JobID: "workbook-1", Type: taskWarehouseBalance, Stage: test.stage, FinalizeAttemptMicros: 42,
			})
			if test.wantErrPart == "" && err != nil {
				t.Fatalf("stage should be acknowledged: %v", err)
			}
			if test.wantErrPart != "" && (err == nil || !strings.Contains(err.Error(), test.wantErrPart)) {
				t.Fatalf("expected retryable %q error, got %v", test.wantErrPart, err)
			}
			if jobs.failCode != "" {
				t.Fatalf("stage set terminal failure %q", jobs.failCode)
			}
		})
	}
}

func TestWorkbookTaskInvalidFinalizeReturnsToReview(t *testing.T) {
	const jobID = "workbook-1"
	const reviewKey = "jobs/workbook-1/reviews/committed.json"
	storage := &fakeStorage{objects: map[string][]byte{
		workbookTaskReportKey(jobID, nil): []byte(`{"workbook_task":{"kind":"office_transfer","balance":{}}}`),
		reviewKey:                         []byte(`{"workbook_task":{"kind":"warehouse_balance","balance":{}}}`),
	}}
	jobs := &fakeJobStore{}
	processor := newProcessor(storage, jobs, &fakeReportStore{})
	duplicatedEdit := port.MessageEdit{Key: "row", Field: "quantity", Value: "1"}
	err := processor.Handle(t.Context(), port.JobMessage{
		JobID: jobID, Type: taskWarehouseBalance, Stage: port.StageFinalize, FinalizeAttemptMicros: 42,
		Inputs: []port.MessageFile{{Role: port.RoleWorkbookReview, StorageKey: reviewKey}},
		Edits:  []port.MessageEdit{duplicatedEdit, duplicatedEdit},
	})
	if err != nil {
		t.Fatalf("invalid edit should be acknowledged: %v", err)
	}
	if len(jobs.statuses) != 1 || jobs.statuses[0] != "needs_review" || jobs.failText == "" || jobs.failCode != "" {
		t.Fatalf("states=%v message=%q failure=%q", jobs.statuses, jobs.failText, jobs.failCode)
	}
}

func TestProcessJobFinalizeAppliesEditsAndCompletesTheJob(t *testing.T) {
	storage := newStorageWithInputs()
	jobs := &fakeJobStore{}
	reports := &fakeReportStore{}
	processor := newProcessor(storage, jobs, reports)

	if err := processor.Handle(context.Background(), processMessage()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	message := processMessage()
	message.Stage = port.StageFinalize
	message.Edits = []port.MessageEdit{{Key: "blank-1:2", Value: "7", Comment: "договорились с поставщиком"}}

	if err := processor.Handle(context.Background(), message); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	last := jobs.statuses[len(jobs.statuses)-1]
	if last != "completed" {
		t.Fatalf("expected the job to complete, got %q", last)
	}

	chunk, ok := storage.objects[preview.ChunkKey("job-1", "output-2", 0, 0)]
	if !ok {
		t.Fatal("finalize must rewrite the source preview so fact and comment are visible")
	}
	snapshot, err := preview.Decode([]preview.Object{{Name: "meta.json.gz", Content: storage.objects[preview.MetaKey("job-1", "output-2")]}, {Name: "s0/c0.json.gz", Content: chunk}})
	if err != nil {
		t.Fatalf("decode rewritten preview: %v", err)
	}
	window, err := snapshot.Window(0, 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(window.Rows) == 0 || !containsCell(window.Rows[0], "7") {
		t.Fatalf("source preview should contain the edited fact quantity, got %#v", window.Rows)
	}
}

func containsCell(row []string, needle string) bool {
	for _, cell := range row {
		if cell == needle {
			return true
		}
	}
	return false
}

func TestProcessJobRejectsAMessageWithoutABlank(t *testing.T) {
	jobs := &fakeJobStore{}
	message := processMessage()
	message.Inputs = message.Inputs[:1]

	if err := newProcessor(newStorageWithInputs(), jobs, &fakeReportStore{}).Handle(context.Background(), message); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if jobs.failCode != "invalid_input" {
		t.Fatalf("expected an invalid_input failure, got %q", jobs.failCode)
	}
}

type fakeNorthCalc struct {
	needs []calculation.NorthNeed
	stock []calculation.TyumenStock
}

func (f *fakeNorthCalc) Adjust(context.Context, string, float64) (float64, error) { return 0, nil }

func (f *fakeNorthCalc) AdjustQuantity(context.Context, float64, float64, bool, string, brand.RuleConfig) (brand.AdjustedQuantity, error) {
	return brand.AdjustedQuantity{}, nil
}

func (f *fakeNorthCalc) Recommend(_ context.Context, _ string, _ string, _ float64, rows []orderfill.RecommendRow) ([]orderfill.RecommendRow, error) {
	return rows, nil
}

func (f *fakeNorthCalc) NorthPlan(_ context.Context, _ string, needs []calculation.NorthNeed, stock []calculation.TyumenStock) ([]calculation.NorthRow, error) {
	f.needs = needs
	f.stock = stock
	if len(needs) == 0 {
		return nil, nil
	}
	return []calculation.NorthRow{{Article: needs[0].Article, Name: "Cream", SupplierQty: 10, Comment: "order"}}, nil
}

func TestProcessJobNorthMergeBuildsReport(t *testing.T) {
	storage := &fakeStorage{objects: map[string][]byte{
		"jobs/job-1/inputs/surgut.xlsx": []byte("north-blank"),
	}}
	jobs := &fakeJobStore{}
	calc := &fakeNorthCalc{}
	now := func() time.Time { return time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC) }
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	grids := testGrids()
	grids["north-blank"] = [][]string{
		{"Артикул", "Наименование", "Объем", "Кол-во", "Шт. в коробке"},
		{"A1", "Cream", "50 мл", "10", "3"},
	}
	processor := NewProcessJob(fakeCodec{grids: grids}, storage, jobs, &fakeReportStore{}, now, logger, nil, calc, exactJobMatcher{}, identityBrand{})

	err := processor.Handle(t.Context(), port.JobMessage{
		JobID: "job-1",
		Type:  "north_merge",
		Brand: "angiopharm",
		Inputs: []port.MessageFile{
			{Role: port.RoleBlank, Name: "Сургут.xlsx", StorageKey: "jobs/job-1/inputs/surgut.xlsx"},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(jobs.statuses) < 2 || jobs.statuses[len(jobs.statuses)-1] != "needs_review" {
		t.Fatalf("statuses=%v", jobs.statuses)
	}
	raw, ok := storage.objects["jobs/job-1/report.json"]
	if !ok {
		t.Fatal("north report must be stored as report.json")
	}
	var report north.Report
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	if report.Summary.Kind != "angiopharm" || len(report.PlanRows) != 1 || report.PlanRows[0].ActualSupplierOrder != 10 {
		t.Fatalf("report=%+v", report)
	}
	if len(calc.needs) != 1 || calc.needs[0].City != "surgut" || calc.needs[0].Qty != 10 {
		t.Fatalf("calc needs=%v", calc.needs)
	}
	if _, ok := storage.objects["jobs/job-1/preview/output-1/meta.json.gz"]; !ok {
		t.Fatal("north preview must be written")
	}
}

func TestProcessJobNorthMergeRejectsBlankWithoutCity(t *testing.T) {
	storage := &fakeStorage{objects: map[string][]byte{
		"jobs/job-1/inputs/blank.xlsx": []byte("north-blank"),
	}}
	jobs := &fakeJobStore{}
	now := func() time.Time { return time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC) }
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	grids := testGrids()
	grids["north-blank"] = [][]string{
		{"Артикул", "Наименование", "Объем", "Кол-во", "Шт. в коробке"},
		{"A1", "Cream", "50 мл", "10", "3"},
	}
	processor := NewProcessJob(fakeCodec{grids: grids}, storage, jobs, &fakeReportStore{}, now, logger, nil, &fakeNorthCalc{}, exactJobMatcher{}, identityBrand{})
	err := processor.Handle(t.Context(), port.JobMessage{
		JobID: "job-1",
		Type:  "north_merge",
		Brand: "angiopharm",
		Inputs: []port.MessageFile{
			{Role: port.RoleBlank, Name: "blank.xlsx", StorageKey: "jobs/job-1/inputs/blank.xlsx"},
		},
	})
	if err != nil {
		t.Fatalf("user error must not retry: %v", err)
	}
	if jobs.failCode != "invalid_input" {
		t.Fatalf("failCode=%q", jobs.failCode)
	}
}

func TestProcessJobNorthMergeFinalizeCompletes(t *testing.T) {
	storage := &fakeStorage{objects: map[string][]byte{
		"jobs/job-1/inputs/surgut.xlsx": []byte("north-blank"),
	}}
	jobs := &fakeJobStore{}
	now := func() time.Time { return time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC) }
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	grids := testGrids()
	grids["north-blank"] = [][]string{
		{"Артикул", "Наименование", "Объем", "Кол-во", "Шт. в коробке"},
		{"A1", "Cream", "50 мл", "10", "3"},
	}
	processor := NewProcessJob(fakeCodec{grids: grids}, storage, jobs, &fakeReportStore{}, now, logger, nil, &fakeNorthCalc{}, exactJobMatcher{}, identityBrand{})
	msg := port.JobMessage{
		JobID: "job-1",
		Type:  "north_merge",
		Brand: "angiopharm",
		Inputs: []port.MessageFile{
			{Role: port.RoleBlank, Name: "Сургут.xlsx", StorageKey: "jobs/job-1/inputs/surgut.xlsx"},
		},
	}
	if err := processor.Handle(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	msg.Stage = port.StageFinalize
	msg.Edits = []port.MessageEdit{{Key: "A1", Value: "12"}}
	if err := processor.Handle(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	if jobs.statuses[len(jobs.statuses)-1] != "completed" {
		t.Fatalf("statuses=%v", jobs.statuses)
	}
	raw, ok := storage.objects["jobs/job-1/report.json"]
	if !ok {
		t.Fatal("north report must remain after finalize")
	}
	var report north.Report
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	if report.PlanRows[0].ActualSupplierOrder != 12 {
		t.Fatalf("actual after finalize=%v", report.PlanRows[0].ActualSupplierOrder)
	}
}

func TestProcessJobNorthMergeReadsTyumenTarget(t *testing.T) {
	storage := &fakeStorage{objects: map[string][]byte{
		"jobs/job-1/inputs/surgut.xlsx": []byte("north-blank"),
		"jobs/job-1/inputs/tyumen.xlsx": []byte("tyumen-source"),
	}}
	jobs := &fakeJobStore{}
	calc := &fakeNorthCalc{}
	now := func() time.Time { return time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC) }
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	grids := testGrids()
	grids["north-blank"] = [][]string{
		{"Артикул", "Наименование", "Объем", "Кол-во", "Шт. в коробке"},
		{"A1", "Cream", "50 мл", "10", "3"},
	}
	grids["tyumen-source"] = [][]string{
		{"Артикул", "Товар", "Рекомендуемый заказ", "Остаток", "В пути", "Заказано по факту", "Комментарий", "Целевой запас"},
		{"A1", "Cream", "0", "20", "0", "", "", "5"},
	}
	processor := NewProcessJob(fakeCodec{grids: grids}, storage, jobs, &fakeReportStore{}, now, logger, nil, calc, exactJobMatcher{}, identityBrand{})
	err := processor.Handle(t.Context(), port.JobMessage{
		JobID: "job-1",
		Type:  "north_merge",
		Brand: "angiopharm",
		Inputs: []port.MessageFile{
			{Role: port.RoleBlank, Name: "Сургут.xlsx", StorageKey: "jobs/job-1/inputs/surgut.xlsx"},
			{Role: port.RoleSource, Name: "Тюмень.xlsx", StorageKey: "jobs/job-1/inputs/tyumen.xlsx"},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(calc.stock) != 1 || calc.stock[0].Target != 5 || calc.stock[0].Stock != 20 {
		t.Fatalf("tyumen stock=%+v", calc.stock)
	}
}

func TestCombineTyumenLocationsKeepsWarehouseAvailabilitySeparate(t *testing.T) {
	office := []north.Stock{{Article: "A1", Name: "Cream", Stock: 20, InTransit: 2, Target: 5}}
	warehouse := []north.Stock{
		{Article: "A1", Name: "Cream", Stock: 10, InTransit: 3},
		{Article: "A2", Name: "Serum", Stock: 8},
	}

	combined, calcRows := combineTyumenLocations(office, warehouse)

	if len(combined) != 2 || combined[0].Article != "A1" || combined[0].Stock != 30 || combined[0].InTransit != 5 {
		t.Fatalf("combined=%+v", combined)
	}
	if len(calcRows) != 2 || !calcRows[0].HasWarehouseStock || calcRows[0].WarehouseStock != 10 || calcRows[0].WarehouseTransit != 3 {
		t.Fatalf("calculation rows=%+v", calcRows)
	}
	if !calcRows[1].HasWarehouseStock || calcRows[1].Stock != 8 || calcRows[1].WarehouseStock != 8 {
		t.Fatalf("warehouse-only row=%+v", calcRows[1])
	}
}

func TestUserMessagePreservesValidUTF8(t *testing.T) {
	sentinel := orderfill.ErrInvalidInput.Error()
	wrapped := fmt.Errorf("таблица офиса: %w: позиция %q встречается несколько раз", orderfill.ErrInvalidInput, "2505")
	got := userMessage(wrapped)
	if !utf8.ValidString(got) {
		t.Fatalf("userMessage returned invalid UTF-8: %q", got)
	}
	if !strings.Contains(got, "позиция") || !strings.Contains(got, "встречается") {
		t.Fatalf("userMessage lost the user-facing detail: %q", got)
	}
	if strings.Contains(got, sentinel) {
		t.Fatalf("userMessage must strip the sentinel prefix, got: %q", got)
	}
}

func TestUserMessageDirectErrInvalidInput(t *testing.T) {
	got := userMessage(orderfill.ErrInvalidInput)
	if got != orderfill.ErrInvalidInput.Error() {
		t.Fatalf("userMessage(direct sentinel) = %q, want %q", got, orderfill.ErrInvalidInput.Error())
	}
}

func TestUserMessageNonInvalidError(t *testing.T) {
	got := userMessage(errors.New("network timeout"))
	const generic = "Не удалось обработать файлы. Попробуйте еще раз или обратитесь в поддержку."
	if got != generic {
		t.Fatalf("userMessage(non-invalid) = %q, want %q", got, generic)
	}
}

func TestPartialRefinalizationKeepsPriorQuantities(t *testing.T) {
	t.Parallel()
	codec := xlsx.NewCodec()
	store := newStorageWithInputs()
	for name, grid := range testGrids() {
		if name == "blank" {
			grid[0] = append(grid[0], "Цена")
			grid[1] = append(grid[1], "100")
		}
		rows := make([][]any, 0, len(grid)-1)
		for _, cells := range grid[1:] {
			row := make([]any, len(cells))
			for i, value := range cells {
				row[i] = value
			}
			rows = append(rows, row)
		}
		book, err := codec.(spreadsheet.TableCodec).NewTable("Лист1", grid[0], rows)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := book.Save()
		if err != nil {
			t.Fatal(err)
		}
		key := "jobs/job-1/inputs/0-source.xlsx"
		if name == "blank" {
			key = "jobs/job-1/inputs/1-blank.xlsx"
		}
		store.objects[key] = raw
	}
	jobs, reports := &fakeJobStore{}, &fakeReportStore{}
	processor := newProcessor(store, jobs, reports)
	processor.codec = codec
	msg := processMessage()
	if err := processor.Handle(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	msg.Stage = port.StageFinalize
	msg.Edits = []port.MessageEdit{{Key: reports.rows[0].Key, Value: "7", Comment: "согласовано"}}
	msg.BudgetPricing = []orderfill.BudgetPricing{{RowKey: reports.rows[0].Key, PriceColumn: 6, BasePrice: 100, Discount: 30, Price: 70}}
	if err := processor.Handle(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	msg.Edits = nil
	msg.BudgetPricing = nil
	msg.IncludeBlankStocks = true
	if err := processor.Handle(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	raw, err := store.Get(t.Context(), jobs.outputs[0].StorageKey)
	if err != nil {
		t.Fatal(err)
	}
	book, err := codec.Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	sheet := book.Sheets()[0]
	if sheet.Value(2, 4) != "7" {
		t.Fatalf("prior quantity lost: %s", sheet.Value(2, 4))
	}
	if sheet.Value(2, 6) != "70" {
		t.Fatalf("agreed price lost: %s", sheet.Value(2, 6))
	}
	msg.ReplaceBudgetPricing = true
	if err := processor.Handle(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	raw, err = store.Get(t.Context(), jobs.outputs[0].StorageKey)
	if err != nil {
		t.Fatal(err)
	}
	book, err = codec.Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	sheet = book.Sheets()[0]
	if sheet.Value(2, 6) != "100" || sheet.Value(2, 4) != "7" || reports.rows[0].AgreedPricing != nil {
		t.Fatal("explicit empty pricing must reset discount without resetting quantity")
	}
}
