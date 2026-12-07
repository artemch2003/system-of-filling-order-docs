package domain

import (
	"fmt"
	"path"
	"strings"
	"time"
)

type Type string

const (
	TypeOrderFill        Type = "order_fill"
	TypeNorthMerge       Type = "north_merge"
	TypeTableRecalculate Type = "table_recalculate"
	TypeWarehouseBalance Type = "warehouse_balance"
	TypeOfficeTransfer   Type = "office_transfer"
	TypeTransitInvoices  Type = "transit_invoices"
)

type Status string

const (
	StatusQueued      Status = "queued"
	StatusProcessing  Status = "processing"
	StatusNeedsReview Status = "needs_review"
	StatusFinalizing  Status = "finalizing"
	StatusCompleted   Status = "completed"
	StatusFailed      Status = "failed"
)

type Role string

const (
	RoleSource     Role = "source"
	RoleBlank      Role = "blank"
	RoleBlankHome  Role = "blank-home"
	RoleBlankProff Role = "blank-proff"
	RoleWarehouse  Role = "warehouse"
	RoleInvoice    Role = "invoice"
)

type Job struct {
	ID              string
	Type            Type
	Status          Status
	OwnerUserID     string
	CompanyID       string
	MatchingMode    MatchingMode
	CreatedAt       time.Time
	UpdatedAt       time.Time
	ErrorMessage    string
	Progress        float64
	ProgressMessage string
	InputFiles      []FileRef
	OutputFiles     []FileRef
}

type FileRef struct {
	ID          string
	JobID       string
	Kind        string
	ObjectKey   string
	Name        string
	ContentType string
}

type UploadMeta struct {
	Role Role
	Name string
}

type CompanyConfig struct {
	MatchingMode MatchingMode
	OrderProfile OrderProfile
}

type OrderProfile struct {
	LegalName           string
	Consignee           string
	Address             string
	ContactName         string
	ContactPhone        string
	Carrier             string
	DeliveryPayer       string
	DeliveryDestination string
	BrandTerms          []BrandTerms
}

type BrandTerms struct {
	Brand               string
	DealerName          string
	PaymentMethod       string
	PaymentControl      string
	CustomerType        string
	DiscountBasisPoints int32
	DiscountSet         bool
}

func ParseType(raw string) (Type, error) {
	switch Type(raw) {
	case TypeOrderFill, TypeNorthMerge, TypeTableRecalculate, TypeWarehouseBalance, TypeOfficeTransfer, TypeTransitInvoices:
		return Type(raw), nil
	default:
		return "", fmt.Errorf("%w: unsupported job type %q", ErrInvalid, raw)
	}
}

func (t Type) IsWorkbookTask() bool {
	return t == TypeWarehouseBalance || t == TypeOfficeTransfer || t == TypeTransitInvoices
}

func NewJob(id string, jobType Type, ownerUserID, companyID string, mode MatchingMode, now time.Time, files []FileRef) (Job, error) {
	if strings.TrimSpace(id) == "" {
		return Job{}, fmt.Errorf("%w: job id is required", ErrInvalid)
	}
	if _, err := ParseType(string(jobType)); err != nil {
		return Job{}, err
	}
	if strings.TrimSpace(ownerUserID) == "" || strings.TrimSpace(companyID) == "" {
		return Job{}, fmt.Errorf("%w: job owner is required", ErrInvalid)
	}
	if len(files) == 0 {
		return Job{}, fmt.Errorf("%w: at least one file is required", ErrInvalid)
	}
	if mode == "" {
		mode = MatchingModeStandard
	}
	timestamp := now.UTC()
	return Job{
		ID:           id,
		Type:         jobType,
		Status:       StatusQueued,
		OwnerUserID:  ownerUserID,
		CompanyID:    companyID,
		MatchingMode: mode,
		CreatedAt:    timestamp,
		UpdatedAt:    timestamp,
		InputFiles:   files,
		OutputFiles:  []FileRef{},
	}, nil
}

func ValidateUploads(jobType Type, uploads []UploadMeta) error {
	if len(uploads) == 0 {
		return fmt.Errorf("%w: at least one file is required", ErrInvalid)
	}
	blanks := 0
	sources := 0
	warehouses := 0
	invoices := 0
	seen := map[string]struct{}{}
	for _, upload := range uploads {
		if strings.TrimSpace(upload.Name) == "" {
			return fmt.Errorf("%w: file name is required", ErrInvalid)
		}
		extension := strings.ToLower(path.Ext(upload.Name))
		isInvoice := jobType == TypeTransitInvoices && upload.Role == RoleInvoice
		supportedFormat := hasWorkbookExtension(upload.Name) || isInvoice && extension == ".pdf"
		if !supportedFormat {
			if isInvoice {
				return fmt.Errorf("%w: счёт «%s» должен быть в формате PDF, XLSX, XLSM или XLS", ErrInvalid, upload.Name)
			}
			return fmt.Errorf("%w: file %q must be .xlsx or .xlsm or .xls", ErrInvalid, upload.Name)
		}
		key := strings.ToLower(strings.TrimSpace(upload.Name))
		if _, dup := seen[key]; dup && !jobType.IsWorkbookTask() {
			return fmt.Errorf("%w: файл %q загружен дважды", ErrInvalid, upload.Name)
		}
		seen[key] = struct{}{}
		switch upload.Role {
		case RoleBlank, RoleBlankHome, RoleBlankProff:
			blanks++
		case RoleSource:
			sources++
		case RoleWarehouse:
			warehouses++
		case RoleInvoice:
			if jobType != TypeTransitInvoices {
				return fmt.Errorf("%w: счета можно загрузить только в режиме «Товар в пути»", ErrInvalid)
			}
			invoices++
		default:
			return fmt.Errorf("%w: unsupported file role %q", ErrInvalid, upload.Role)
		}
	}
	if warehouses > 1 {
		return fmt.Errorf("%w: at most one warehouse file is allowed", ErrInvalid)
	}
	switch jobType {
	case TypeOrderFill:
		for _, upload := range uploads {
			if upload.Role == RoleBlankHome || upload.Role == RoleBlankProff {
				return fmt.Errorf("%w: variant blanks are supported only for north merge", ErrInvalid)
			}
		}
		if blanks == 0 {
			return fmt.Errorf("%w: blank_files is required", ErrInvalid)
		}
		if blanks > 2 {
			return fmt.Errorf("%w: order fill accepts at most two blank_files", ErrInvalid)
		}
		if sources != 1 {
			return fmt.Errorf("%w: exactly one source_file is required", ErrInvalid)
		}
	case TypeTableRecalculate:
		if sources != 1 || blanks != 0 {
			return fmt.Errorf("%w: пересчёт принимает одну таблицу продаж и необязательный склад без бланка", ErrInvalid)
		}
	case TypeWarehouseBalance, TypeOfficeTransfer:
		if sources != 1 || warehouses != 1 || blanks != 0 {
			return fmt.Errorf("%w: для перемещения загрузите две таблицы разных складов", ErrInvalid)
		}
	case TypeTransitInvoices:
		if sources != 1 || invoices < 1 || blanks != 0 || warehouses != 0 {
			return fmt.Errorf("%w: загрузите исходную таблицу ANGIOPHARM и оплаченные счета", ErrInvalid)
		}
	case TypeNorthMerge:
		if blanks == 0 {
			return fmt.Errorf("%w: blank_files is required", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: unsupported job type %q", ErrInvalid, jobType)
	}
	return nil
}

func SafeFileName(value string) string {
	normalized := strings.ReplaceAll(strings.TrimSpace(value), "\\", "/")
	base := path.Base(normalized)
	if base == "." || base == "/" {
		return "file"
	}
	return base
}

func hasWorkbookExtension(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.HasSuffix(lower, ".xlsx") || strings.HasSuffix(lower, ".xlsm") || strings.HasSuffix(lower, ".xls")
}

func (j Job) CanAcceptEdits() bool {
	if j.Type == TypeTableRecalculate {
		return false
	}
	return j.Status == StatusNeedsReview || j.Status == StatusCompleted
}

func (j *Job) Fail(message string, now time.Time) {
	j.Status = StatusFailed
	j.ErrorMessage = message
	j.UpdatedAt = now.UTC()
}
