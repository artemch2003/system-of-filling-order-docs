package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	filesv1 "order-fill/backend/proto/gen/go/orderfill/files/v1"
	jobsv1 "order-fill/backend/proto/gen/go/orderfill/jobs/v1"
	"order-fill/backend/services/gateway-service/internal/clients"
)

type uploadFileClient struct {
	filesv1.FileServiceClient
	requests []*filesv1.PutObjectRequest
}

func (c *uploadFileClient) PutObject(_ context.Context, req *filesv1.PutObjectRequest, _ ...grpc.CallOption) (*filesv1.PutObjectResponse, error) {
	c.requests = append(c.requests, req)
	id := "file-" + req.GetName()
	return &filesv1.PutObjectResponse{Object: &filesv1.ObjectMeta{Id: id}}, nil
}

func (c *uploadFileClient) GetObject(context.Context, *filesv1.GetObjectRequest, ...grpc.CallOption) (*filesv1.GetObjectResponse, error) {
	return nil, errors.New("not found")
}

type uploadJobClient struct {
	jobsv1.JobServiceClient
	request *jobsv1.CreateJobRequest
}

func (c *uploadJobClient) CreateJob(_ context.Context, req *jobsv1.CreateJobRequest, _ ...grpc.CallOption) (*jobsv1.CreateJobResponse, error) {
	c.request = req
	return &jobsv1.CreateJobResponse{Job: &jobsv1.Job{
		Id: "job-1", Type: req.GetType(), Status: "queued", OwnerUserId: "user-1", CompanyId: "company-1",
	}}, nil
}

func (c *uploadJobClient) ListFiles(context.Context, *jobsv1.ListFilesRequest, ...grpc.CallOption) (*jobsv1.ListFilesResponse, error) {
	return &jobsv1.ListFilesResponse{}, nil
}

type failingJobClient struct {
	jobsv1.JobServiceClient
	err error
}

func (c *failingJobClient) CreateJob(context.Context, *jobsv1.CreateJobRequest, ...grpc.CallOption) (*jobsv1.CreateJobResponse, error) {
	return nil, c.err
}

func TestCreateOrderFillUploadsWarehouseWithItsOwnRole(t *testing.T) {
	t.Parallel()

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	addFile := func(field, name string) {
		t.Helper()
		part, err := form.CreateFormFile(field, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, name); err != nil {
			t.Fatal(err)
		}
	}
	addFile("source_file", "office.xlsx")
	addFile("warehouse_file", "warehouse.xlsx")
	addFile("blank_files", "blank.xlsx")
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}

	files := &uploadFileClient{}
	jobs := &uploadJobClient{}
	api := &API{Clients: clients.Clients{Files: files, Jobs: jobs}}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/order-fill", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req = req.WithContext(withUser(t.Context(), User{ID: "user-1", CompanyID: "company-1", Role: "purchaser"}))
	rec := httptest.NewRecorder()

	api.createOrderFill(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(files.requests) != 3 {
		t.Fatalf("uploads=%d want 3", len(files.requests))
	}
	wantPrefixes := []string{"source/", "warehouse/", "blank/"}
	for i, want := range wantPrefixes {
		if key := files.requests[i].GetKey(); !strings.HasPrefix(key, want) {
			t.Fatalf("upload %d key=%q want prefix %q", i, key, want)
		}
	}
	if jobs.request == nil {
		t.Fatal("job was not created")
	}
	wantIDs := []string{"file-office.xlsx", "file-warehouse.xlsx", "file-blank.xlsx"}
	if got := jobs.request.GetInputFileIds(); strings.Join(got, ",") != strings.Join(wantIDs, ",") {
		t.Fatalf("input ids=%v want %v", got, wantIDs)
	}
}

func TestCreateNorthMergeKeepsChristinaVariants(t *testing.T) {
	t.Parallel()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for _, item := range []struct{ field, name string }{{"blank_home_files", "surgut-home.xlsx"}, {"blank_proff_files", "surgut-proff.xlsx"}} {
		part, err := form.CreateFormFile(item.field, item.name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(part, item.name)
	}
	_ = form.WriteField("brand", "christina")
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	files := &uploadFileClient{}
	jobs := &uploadJobClient{}
	api := &API{Clients: clients.Clients{Files: files, Jobs: jobs}}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/north-merge", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req = req.WithContext(withUser(t.Context(), User{ID: "user-1", CompanyID: "company-1", Role: "purchaser"}))
	recorder := httptest.NewRecorder()
	api.createNorthMerge(recorder, req)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if got := []string{files.requests[0].GetKey(), files.requests[1].GetKey()}; !strings.HasPrefix(got[0], "blank-home/") || !strings.HasPrefix(got[1], "blank-proff/") {
		t.Fatalf("variant keys=%v", got)
	}
}

func TestCreateOrderFillRejectsNonWorkbookAsBadRequest(t *testing.T) {
	t.Parallel()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	addFile := func(field, name string) {
		t.Helper()
		part, err := form.CreateFormFile(field, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, name); err != nil {
			t.Fatal(err)
		}
	}
	addFile("source_file", "qa-not-excel.txt")
	addFile("blank_files", "blank.xlsx")
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}

	api := &API{Clients: clients.Clients{
		Files: &uploadFileClient{},
		Jobs:  &failingJobClient{err: status.Error(codes.InvalidArgument, `invalid job: file "qa-not-excel.txt" must be .xlsx or .xlsm`)},
	}}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/order-fill", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req = req.WithContext(withUser(t.Context(), User{ID: "user-1", CompanyID: "company-1", Role: "purchaser"}))
	rec := httptest.NewRecorder()

	api.createOrderFill(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"code":"bad_request"`) {
		t.Fatalf("body=%s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "must be .xlsx or .xlsm") {
		t.Fatalf("body=%s", rec.Body.String())
	}
}

type workbookReviewJobs struct {
	jobsv1.JobServiceClient
	files []*jobsv1.FileRef
}

func (c workbookReviewJobs) GetJob(context.Context, *jobsv1.GetJobRequest, ...grpc.CallOption) (*jobsv1.GetJobResponse, error) {
	return &jobsv1.GetJobResponse{Job: &jobsv1.Job{Id: "job-1", Type: "warehouse_balance", OwnerUserId: "user-1"}}, nil
}

func (c workbookReviewJobs) ListFiles(context.Context, *jobsv1.ListFilesRequest, ...grpc.CallOption) (*jobsv1.ListFilesResponse, error) {
	return &jobsv1.ListFilesResponse{Files: c.files}, nil
}

type workbookReviewObjects struct {
	filesv1.FileServiceClient
	contents map[string]string
}

func (c workbookReviewObjects) GetObject(_ context.Context, req *filesv1.GetObjectRequest, _ ...grpc.CallOption) (*filesv1.GetObjectResponse, error) {
	body, ok := c.contents[req.GetKey()]
	if !ok {
		return nil, errors.New("not found")
	}
	return &filesv1.GetObjectResponse{Body: []byte(body)}, nil
}

func TestWorkbookReportUsesPublishedReviewAndHidesInternalFile(t *testing.T) {
	t.Parallel()

	const reviewKey = "jobs/job-1/reviews/published.json"
	files := []*jobsv1.FileRef{
		{Id: "workbook-review", Kind: "workbook-review", ObjectKey: reviewKey},
		{Id: "output-1", Name: "transfer.xlsx", ObjectKey: "jobs/job-1/outputs/transfer.xlsx"},
	}
	objects := workbookReviewObjects{contents: map[string]string{
		"jobs/job-1/report.json": `{"review":"legacy"}`,
		reviewKey:                `{"review":"published"}`,
	}}
	api := &API{Clients: clients.Clients{Files: objects, Jobs: workbookReviewJobs{files: files}}}
	ctx := withUser(t.Context(), User{ID: "user-1", CompanyID: "company-1", Role: "purchaser"})
	tests := []struct {
		name        string
		handler     http.HandlerFunc
		status      int
		contains    string
		notContains string
	}{
		{"report", api.getReport, http.StatusOK, `"published"`, `"legacy"`},
		{"job", api.getJob, http.StatusOK, "transfer.xlsx", "workbook-review"},
		{"file list", api.listFiles, http.StatusOK, "transfer.xlsx", "workbook-review"},
		{"direct download", api.downloadFile, http.StatusNotFound, `"code":"not_found"`, `"published"`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
			request.SetPathValue("job_id", "job-1")
			request.SetPathValue("file_id", "workbook-review")
			response := httptest.NewRecorder()
			test.handler(response, request)
			body := response.Body.String()
			if response.Code != test.status || !strings.Contains(body, test.contains) || strings.Contains(body, test.notContains) {
				t.Fatalf("status=%d body=%s", response.Code, body)
			}
		})
	}

	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	request.SetPathValue("job_id", "job-1")
	api.Clients.Jobs = workbookReviewJobs{files: files[:1]}
	response := httptest.NewRecorder()
	api.downloadArchive(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("review-only archive status=%d body=%s", response.Code, response.Body.String())
	}

	api.Clients.Jobs = workbookReviewJobs{}
	response = httptest.NewRecorder()
	api.getReport(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"legacy"`) {
		t.Fatalf("legacy report status=%d body=%s", response.Code, response.Body.String())
	}
}
