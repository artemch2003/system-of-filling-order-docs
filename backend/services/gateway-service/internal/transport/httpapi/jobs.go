package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"order-fill/backend/pkg/grpcutil"
	filesv1 "order-fill/backend/proto/gen/go/orderfill/files/v1"
	identityv1 "order-fill/backend/proto/gen/go/orderfill/identity/v1"
	jobsv1 "order-fill/backend/proto/gen/go/orderfill/jobs/v1"
	"order-fill/backend/services/gateway-service/internal/preview"
)

func (a *API) createOrderFill(w http.ResponseWriter, r *http.Request) {
	a.createJob(w, r, "order_fill")
}

func (a *API) createNorthMerge(w http.ResponseWriter, r *http.Request) {
	a.createJob(w, r, "north_merge")
}

func (a *API) createJob(w http.ResponseWriter, r *http.Request, jobType string) {
	user, ok := userFrom(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication is required")
		return
	}
	if user.CompanyID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "company_id is required")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, grpcutil.MaxMsgSize)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	if jobType == "order_fill" {
		switch r.FormValue("mode") {
		case "":
		case "recalculate":
			jobType = "table_recalculate"
		case "warehouse-balance":
			jobType = "warehouse_balance"
		case "office-transfer":
			jobType = "office_transfer"
		case "transit-invoices":
			jobType = "transit_invoices"
		default:
			writeError(w, http.StatusBadRequest, "bad_request", "unknown order mode")
			return
		}
	}
	ids := make([]string, 0)
	if jobType == "north_merge" {
		uploaded, err := a.uploadParts(r, "tyumen_source_file", "source", false)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		ids = append(ids, uploaded...)
	} else {
		uploaded, err := a.uploadParts(r, "source_file", "source", true)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		ids = append(ids, uploaded...)
	}
	warehouse, err := a.uploadParts(r, "warehouse_file", "warehouse", jobType == "warehouse_balance" || jobType == "office_transfer")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	ids = append(ids, warehouse...)
	if jobType == "transit_invoices" {
		invoices, err := a.uploadParts(r, "invoice_files", "invoice", true)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		ids = append(ids, invoices...)
	}
	requireDefaultBlanks := jobType == "order_fill" || (jobType == "north_merge" && len(r.MultipartForm.File["blank_home_files"]) == 0 && len(r.MultipartForm.File["blank_proff_files"]) == 0)
	blanks, err := a.uploadParts(r, "blank_files", "blank", requireDefaultBlanks)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	ids = append(ids, blanks...)
	if jobType == "north_merge" {
		home, err := a.uploadParts(r, "blank_home_files", "blank-home", false)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		proff, err := a.uploadParts(r, "blank_proff_files", "blank-proff", false)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		ids = append(ids, home...)
		ids = append(ids, proff...)
	}
	resp, err := a.Clients.Jobs.CreateJob(a.jobCtx(r, user), &jobsv1.CreateJobRequest{
		Meta: a.meta(user), Type: jobType, InputFileIds: ids, Brand: r.FormValue("brand"), OrderMonth: r.FormValue("order_month"),
	})
	if err != nil {
		writeGRPCError(w, "create_job_failed", err)
		return
	}
	writeJSON(w, http.StatusAccepted, a.presentJob(r.Context(), user, resp.GetJob()))
}

func (a *API) uploadParts(r *http.Request, field, role string, required bool) ([]string, error) {
	if r.MultipartForm == nil {
		return nil, fmt.Errorf("multipart form is required")
	}
	headers := r.MultipartForm.File[field]
	if len(headers) == 0 {
		if required {
			return nil, fmt.Errorf("%s is required", field)
		}
		return nil, nil
	}
	ids := make([]string, 0, len(headers))
	for _, header := range headers {
		id, err := a.putUpload(r, header, role)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (a *API) putUpload(r *http.Request, header *multipart.FileHeader, role string) (string, error) {
	file, err := header.Open()
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	body, err := io.ReadAll(file)
	if err != nil {
		return "", err
	}
	user, _ := userFrom(r)
	key := role + "/" + grpcutil.NewID() + "/" + header.Filename
	resp, err := a.Clients.Files.PutObject(r.Context(), &filesv1.PutObjectRequest{
		Meta: a.meta(user), Key: key, Name: header.Filename, ContentType: jobUploadContentType(header.Filename, header.Header.Get("Content-Type")), Body: body,
	})
	if err != nil {
		return "", err
	}
	return resp.GetObject().GetId(), nil
}

func (a *API) getJob(w http.ResponseWriter, r *http.Request) {
	user, job, ok := a.loadJob(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, a.withOwnerLogin(r.Context(), user, job, a.presentJob(r.Context(), user, job)))
}

func (a *API) listJobs(w http.ResponseWriter, r *http.Request) {
	user, ok := userFrom(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication is required")
		return
	}
	resp, err := a.Clients.Jobs.ListJobs(a.jobCtx(r, user), &jobsv1.ListJobsRequest{Meta: a.meta(user)})
	if err != nil {
		writeGRPCError(w, "list_jobs_failed", err)
		return
	}
	items := make([]map[string]any, 0, len(resp.GetJobs()))
	wantCompany := strings.TrimSpace(r.URL.Query().Get("company_id"))
	jobs := make([]*jobsv1.Job, 0, len(resp.GetJobs()))
	for _, job := range resp.GetJobs() {
		if wantCompany != "" && job.GetCompanyId() != wantCompany {
			continue
		}
		jobs = append(jobs, job)
	}
	logins := a.ownerLogins(r.Context(), user, jobs)
	for _, job := range jobs {
		item := a.presentJob(r.Context(), user, job)
		item["created_by_login"] = logins[job.GetOwnerUserId()]
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": items})
}

func (a *API) getReport(w http.ResponseWriter, r *http.Request) {
	user, job, ok := a.loadJob(w, r)
	if !ok {
		return
	}
	key := "jobs/" + job.GetId() + "/report.json"
	switch job.GetType() {
	case "office_transfer", "warehouse_balance", "transit_invoices":
		files, err := a.Clients.Jobs.ListFiles(a.jobCtx(r, user), &jobsv1.ListFilesRequest{Meta: a.meta(user), JobId: job.GetId()})
		if err != nil {
			writeGRPCError(w, "read_report_failed", err)
			return
		}
		for _, file := range files.GetFiles() {
			if isWorkbookReviewFile(file) && file.GetObjectKey() != "" {
				key = file.GetObjectKey()
				break
			}
		}
	}
	raw, err := a.getObjectByKeyCtx(r.Context(), user, key)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "report was not found")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func isWorkbookReviewFile(file *jobsv1.FileRef) bool {
	return file.GetId() == "workbook-review" && file.GetKind() == "workbook-review"
}

func (a *API) submitEdits(w http.ResponseWriter, r *http.Request) {
	user, job, ok := a.loadJob(w, r)
	if !ok {
		return
	}
	var payload struct {
		IncludeBlankStocks bool `json:"include_blank_stocks"`
		BudgetPricing      *[]struct {
			RowKey      string  `json:"row_key"`
			PriceColumn int32   `json:"price_column"`
			BasePrice   float64 `json:"base_price"`
			Discount    float64 `json:"discount"`
			Price       float64 `json:"price"`
		} `json:"budget_pricing"`
		Edits []struct {
			Key, Field, Value, Comment string
		} `json:"edits"`
	}
	if !decodeJSON(w, r, &payload, jobJSONLimit) {
		return
	}
	edits := make([]*jobsv1.Edit, 0, len(payload.Edits))
	for _, edit := range payload.Edits {
		edits = append(edits, &jobsv1.Edit{RowKey: edit.Key, Field: edit.Field, Value: edit.Value, Comment: edit.Comment})
	}
	pricing := make([]*jobsv1.BudgetPricing, 0)
	if payload.BudgetPricing != nil {
		for _, entry := range *payload.BudgetPricing {
			pricing = append(pricing, &jobsv1.BudgetPricing{RowKey: entry.RowKey, PriceColumn: entry.PriceColumn, BasePrice: entry.BasePrice, Discount: entry.Discount, Price: entry.Price})
		}
	}
	resp, err := a.Clients.Jobs.SubmitEdits(a.jobCtx(r, user), &jobsv1.SubmitEditsRequest{
		Meta: a.meta(user), JobId: job.GetId(), Edits: edits, IncludeBlankStocks: payload.IncludeBlankStocks, BudgetPricing: pricing, ReplaceBudgetPricing: payload.BudgetPricing != nil,
	})
	if err != nil {
		writeGRPCError(w, "submit_edits_failed", err)
		return
	}
	writeJSON(w, http.StatusAccepted, a.presentJob(r.Context(), user, resp.GetJob()))
}

func (a *API) listFiles(w http.ResponseWriter, r *http.Request) {
	user, job, ok := a.loadJob(w, r)
	if !ok {
		return
	}
	files, err := a.Clients.Jobs.ListFiles(a.jobCtx(r, user), &jobsv1.ListFilesRequest{Meta: a.meta(user), JobId: job.GetId()})
	if err != nil {
		writeGRPCError(w, "read_files_failed", err)
		return
	}
	out := make([]map[string]any, 0)
	for _, file := range files.GetFiles() {
		if isWorkbookReviewFile(file) {
			continue
		}
		if !strings.Contains(file.GetObjectKey(), "/outputs/") && file.GetKind() != "" && !strings.Contains(strings.ToLower(file.GetKind()), "скачать") {
			continue
		}
		if strings.Contains(file.GetObjectKey(), "/outputs/") || strings.Contains(strings.ToLower(file.GetKind()), "скачать") {
			out = append(out, presentOutputFile(job.GetId(), file))
		}
	}
	if len(out) == 0 {
		for _, file := range files.GetFiles() {
			if !isWorkbookReviewFile(file) && (strings.HasPrefix(file.GetId(), "output-") || strings.Contains(file.GetObjectKey(), "/outputs/")) {
				out = append(out, presentOutputFile(job.GetId(), file))
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": out})
}

func presentOutputFile(jobID string, file *jobsv1.FileRef) map[string]any {
	label := file.GetKind()
	if label == "" || label == "source" || label == "blank" {
		label = file.GetName()
	}
	return map[string]any{
		"id": file.GetId(), "label": label, "name": file.GetName(),
		"content_type": file.GetContentType(), "size_bytes": 0,
		"download_path": "/api/v1/jobs/" + jobID + "/files/" + file.GetId(),
	}
}

func (a *API) downloadFile(w http.ResponseWriter, r *http.Request) {
	user, job, ok := a.loadJob(w, r)
	if !ok {
		return
	}
	files, err := a.Clients.Jobs.ListFiles(a.jobCtx(r, user), &jobsv1.ListFilesRequest{Meta: a.meta(user), JobId: job.GetId()})
	if err != nil {
		writeGRPCError(w, "download_failed", err)
		return
	}
	fileID := r.PathValue("file_id")
	for _, file := range files.GetFiles() {
		if file.GetId() != fileID || isWorkbookReviewFile(file) {
			continue
		}
		obj, err := a.Clients.Files.GetObject(r.Context(), &filesv1.GetObjectRequest{Meta: a.meta(user), Key: file.GetObjectKey()})
		if err != nil {
			writeGRPCError(w, "download_failed", err)
			return
		}
		w.Header().Set("Content-Type", obj.GetObject().GetContentType())
		w.Header().Set("Content-Disposition", contentDisposition(file.GetName()))
		w.Header().Set("Content-Length", fmt.Sprint(len(obj.GetBody())))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(obj.GetBody())
		return
	}
	writeError(w, http.StatusNotFound, "not_found", "file was not found")
}

func (a *API) downloadArchive(w http.ResponseWriter, r *http.Request) {
	user, job, ok := a.loadJob(w, r)
	if !ok {
		return
	}
	files, err := a.Clients.Jobs.ListFiles(a.jobCtx(r, user), &jobsv1.ListFilesRequest{Meta: a.meta(user), JobId: job.GetId()})
	if err != nil {
		writeGRPCError(w, "download_archive_failed", err)
		return
	}
	objectRefs := make([]string, 0, len(files.GetFiles()))
	for _, file := range files.GetFiles() {
		if isWorkbookReviewFile(file) {
			continue
		}
		if !strings.Contains(file.GetObjectKey(), "/outputs/") && !strings.HasPrefix(file.GetId(), "output-") {
			continue
		}
		if file.GetObjectKey() != "" {
			objectRefs = append(objectRefs, file.GetObjectKey())
		} else if file.GetId() != "" {
			objectRefs = append(objectRefs, file.GetId())
		}
	}
	if len(objectRefs) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "archive files were not found")
		return
	}
	identity := map[string]string{}
	if raw, err := a.getObjectByKey(r, "jobs/"+job.GetId()+"/identity.json"); err == nil {
		_ = json.Unmarshal(raw, &identity)
	}
	archive, err := a.Clients.Files.CreateArchive(r.Context(), &filesv1.CreateArchiveRequest{
		Meta: a.meta(user), ObjectIds: objectRefs, Name: archiveFileName(identity["brand"], identity["order_month"]),
	})
	if err != nil {
		writeGRPCError(w, "download_archive_failed", err)
		return
	}
	obj, err := a.Clients.Files.GetObject(r.Context(), &filesv1.GetObjectRequest{Meta: a.meta(user), Id: archive.GetObject().GetId()})
	if err != nil {
		writeGRPCError(w, "download_archive_failed", err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", contentDisposition(obj.GetObject().GetName()))
	w.Header().Set("Content-Length", fmt.Sprint(len(obj.GetBody())))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(obj.GetBody())
}

func (a *API) previewMeta(w http.ResponseWriter, r *http.Request) {
	_, job, ok := a.loadJob(w, r)
	if !ok {
		return
	}
	raw, err := a.getObjectByKey(r, preview.MetaKey(job.GetId(), r.PathValue("file_id")))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "preview was not found")
		return
	}
	meta, err := preview.DecodeMeta(raw)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "preview was not found")
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

func (a *API) previewWindow(w http.ResponseWriter, r *http.Request) {
	_, job, ok := a.loadJob(w, r)
	if !ok {
		return
	}
	fileID := r.PathValue("file_id")
	raw, err := a.getObjectByKey(r, preview.MetaKey(job.GetId(), fileID))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "preview was not found")
		return
	}
	meta, err := preview.DecodeMeta(raw)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "preview was not found")
		return
	}
	sheetIndex := queryInt(r, "sheet", 0)
	fromRow := queryInt(r, "from_row", 1)
	toRow := queryInt(r, "to_row", fromRow+99)
	if sheetIndex < 0 || sheetIndex >= len(meta.Sheets) {
		writeError(w, http.StatusNotFound, "not_found", "preview was not found")
		return
	}
	sheet := meta.Sheets[sheetIndex]
	chunkRows := meta.ChunkRows
	fromChunk := preview.ChunkIndex(fromRow, chunkRows)
	toChunk := preview.ChunkIndex(toRow, chunkRows)
	chunks := map[int]preview.Chunk{}
	for index := fromChunk; index <= toChunk; index++ {
		chunkRaw, err := a.getObjectByKey(r, preview.ChunkKey(job.GetId(), fileID, sheet.Index, index))
		if err != nil {
			writeError(w, http.StatusNotFound, "not_found", "preview was not found")
			return
		}
		chunk, err := preview.DecodeChunk(chunkRaw)
		if err != nil {
			writeError(w, http.StatusNotFound, "not_found", "preview was not found")
			return
		}
		chunks[index] = chunk
	}
	window := preview.AssembleWindow(sheet, chunkRows, chunks, fromRow, toRow)
	writeJSON(w, http.StatusOK, map[string]any{
		"sheet_index": sheetIndex, "from_row": window.FromRow, "to_row": window.ToRow,
		"rows": window.Rows, "styles": window.Styles,
	})
}

func (a *API) previewFind(w http.ResponseWriter, r *http.Request) {
	_, job, ok := a.loadJob(w, r)
	if !ok {
		return
	}
	raw, err := a.getObjectByKey(r, preview.MetaKey(job.GetId(), r.PathValue("file_id")))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "preview was not found")
		return
	}
	meta, err := preview.DecodeMeta(raw)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "preview was not found")
		return
	}
	sheetIndex := queryInt(r, "sheet", 0)
	if sheetIndex < 0 || sheetIndex >= len(meta.Sheets) {
		writeJSON(w, http.StatusOK, map[string]any{"found": false, "sheet_index": sheetIndex})
		return
	}
	hit := meta.Sheets[sheetIndex].FindArticle(r.URL.Query().Get("q"))
	writeJSON(w, http.StatusOK, map[string]any{"found": hit.Found, "row": hit.Row, "column": hit.Column, "sheet_index": sheetIndex})
}

func (a *API) loadJob(w http.ResponseWriter, r *http.Request) (User, *jobsv1.Job, bool) {
	user, ok := userFrom(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication is required")
		return User{}, nil, false
	}
	resp, err := a.Clients.Jobs.GetJob(a.jobCtx(r, user), &jobsv1.GetJobRequest{Meta: a.meta(user), JobId: r.PathValue("job_id")})
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "job was not found")
		return User{}, nil, false
	}
	return user, resp.GetJob(), true
}

func (a *API) presentJob(ctx context.Context, user User, job *jobsv1.Job) map[string]any {
	created, _ := time.Parse(time.RFC3339, job.GetCreatedAt())
	if created.IsZero() {
		created = time.Now().UTC()
	}
	updated, _ := time.Parse(time.RFC3339, job.GetUpdatedAt())
	if updated.IsZero() {
		updated = created
	}
	identity := map[string]string{}
	if raw, err := a.getObjectByKeyCtx(ctx, user, "jobs/"+job.GetId()+"/identity.json"); err == nil {
		_ = json.Unmarshal(raw, &identity)
	}
	files, _ := a.Clients.Jobs.ListFiles(grpcutil.WithActorRole(ctx, user.Role), &jobsv1.ListFilesRequest{
		Meta: a.meta(user), JobId: job.GetId(),
	})
	inputs := make([]map[string]any, 0)
	outputs := make([]map[string]any, 0)
	if files != nil {
		for _, file := range files.GetFiles() {
			if isWorkbookReviewFile(file) {
				continue
			}
			item := map[string]any{"id": file.GetId(), "role": file.GetKind(), "name": file.GetName(), "content_type": file.GetContentType(), "size_bytes": 0}
			if strings.Contains(file.GetObjectKey(), "/outputs/") || strings.HasPrefix(file.GetId(), "output-") {
				outputs = append(outputs, presentOutputFile(job.GetId(), file))
				continue
			}
			inputs = append(inputs, item)
		}
	}
	out := map[string]any{
		"id": job.GetId(), "type": job.GetType(), "status": job.GetStatus(),
		"brand": identity["brand"], "order_month": identity["order_month"],
		"company_id": job.GetCompanyId(), "created_by": job.GetOwnerUserId(),
		"created_by_login": "",
		"created_at":       created, "updated_at": updated,
		"input_files": inputs, "output_files": outputs, "progress": job.GetProgress(),
	}
	if job.GetErrorMessage() != "" {
		out["error"] = map[string]string{"code": "processing_error", "message": job.GetErrorMessage()}
	}
	if job.GetOwnerUserId() == user.ID {
		out["created_by_login"] = user.Login
	}
	return out
}

func (a *API) withOwnerLogin(ctx context.Context, user User, job *jobsv1.Job, out map[string]any) map[string]any {
	if job.GetOwnerUserId() == user.ID {
		out["created_by_login"] = user.Login
		return out
	}
	out["created_by_login"] = a.ownerLogins(ctx, user, []*jobsv1.Job{job})[job.GetOwnerUserId()]
	return out
}

func (a *API) ownerLogins(ctx context.Context, user User, jobs []*jobsv1.Job) map[string]string {
	logins := map[string]string{user.ID: user.Login}
	if a.Clients.Identity == nil {
		return logins
	}
	seen := map[string]struct{}{}
	for _, job := range jobs {
		companyID := job.GetCompanyId()
		if companyID == "" {
			continue
		}
		if _, ok := seen[companyID]; ok {
			continue
		}
		seen[companyID] = struct{}{}
		resp, err := a.Clients.Identity.ListUsers(ctx, &identityv1.ListUsersRequest{Meta: a.meta(user), CompanyId: companyID})
		if err != nil {
			continue
		}
		for _, item := range resp.GetUsers() {
			logins[item.GetId()] = item.GetLogin()
		}
	}
	return logins
}

func (a *API) getObjectByKey(r *http.Request, key string) ([]byte, error) {
	user, _ := userFrom(r)
	return a.getObjectByKeyCtx(r.Context(), user, key)
}

func (a *API) getObjectByKeyCtx(ctx context.Context, user User, key string) ([]byte, error) {
	resp, err := a.Clients.Files.GetObject(ctx, &filesv1.GetObjectRequest{Meta: a.meta(user), Key: key})
	if err != nil {
		return nil, err
	}
	return resp.GetBody(), nil
}

func queryInt(r *http.Request, name string, fallback int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return value
}

func archiveFileName(brand, orderMonth string) string {
	safe := strings.TrimSpace(brand)
	if safe == "" {
		safe = "order"
	}
	safe = strings.ReplaceAll(safe, "/", "_")
	month := strings.TrimSpace(orderMonth)
	if month == "" {
		return safe + ".zip"
	}
	return safe + "_" + month + ".zip"
}
