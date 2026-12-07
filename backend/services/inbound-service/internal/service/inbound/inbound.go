package inbound

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"strings"
	"time"

	"github.com/google/uuid"

	"order-fill/backend/services/inbound-service/internal/domain"
)

type Store interface {
	GetSettings(ctx context.Context) (domain.Settings, error)
	UpsertSettings(ctx context.Context, enabled bool, receiveAddress string) (domain.Settings, error)
	IncrWebhookCount(ctx context.Context, isError bool)
	GetCompanyInbound(ctx context.Context, companyID string) (domain.CompanyInbound, error)
	GetCompanyByAllowedSender(ctx context.Context, senderEmail string) (domain.CompanyInbound, error)
	UpsertCompanyInbound(ctx context.Context, companyID, receiveAddress, senderEmail string, enabled bool) (domain.CompanyInbound, error)
	MessageExists(ctx context.Context, providerMessageID string) (bool, error)
	SaveMessage(ctx context.Context, msg domain.MessageSummary, attachments []domain.Attachment, putObjects func(context.Context) error) error
	ListMessages(ctx context.Context, companyID string, limit int) ([]domain.MessageSummary, error)
	GetMessage(ctx context.Context, messageID string) (domain.MessageSummary, error)
	GetMessageAttachments(ctx context.Context, messageID string) ([]domain.Attachment, error)
	GetAttachment(ctx context.Context, attachmentID string) (domain.Attachment, error)
	GetMessageCompany(ctx context.Context, messageID string) (string, error)
	ListDeliveries(ctx context.Context, limit int) ([]domain.MessageSummary, error)
}

type ObjectStore interface {
	Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error
	Get(ctx context.Context, key string) ([]byte, string, error)
}

type Service struct {
	store   Store
	objects ObjectStore
}

func New(store Store, objects ObjectStore) *Service {
	return &Service{store: store, objects: objects}
}

func (s *Service) GetSettings(ctx context.Context) (domain.Settings, error) {
	return s.store.GetSettings(ctx)
}

func (s *Service) UpdateSettings(ctx context.Context, enabled bool, receiveAddress string) (domain.Settings, error) {
	return s.store.UpsertSettings(ctx, enabled, receiveAddress)
}

func (s *Service) GetCompanyInbound(ctx context.Context, companyID string) (domain.CompanyInbound, error) {
	return s.store.GetCompanyInbound(ctx, companyID)
}

func (s *Service) UpdateCompanyInbound(ctx context.Context, companyID, receiveAddress, senderEmail string, enabled bool) (domain.CompanyInbound, error) {
	receiveAddress = strings.TrimSpace(receiveAddress)
	senderEmail = strings.TrimSpace(senderEmail)
	if senderEmail == "" {
		return domain.CompanyInbound{}, domain.ErrInvalid
	}
	return s.store.UpsertCompanyInbound(ctx, companyID, receiveAddress, senderEmail, enabled)
}

func (s *Service) ListMessages(ctx context.Context, companyID string, limit int) ([]domain.MessageSummary, error) {
	return s.store.ListMessages(ctx, companyID, limit)
}

func (s *Service) GetMessage(ctx context.Context, companyID, messageID string) (domain.MessageSummary, error) {
	msg, err := s.store.GetMessage(ctx, messageID)
	if err != nil {
		return domain.MessageSummary{}, err
	}
	if msg.CompanyID != companyID {
		return domain.MessageSummary{}, domain.ErrUnauthorized
	}
	return msg, nil
}

func (s *Service) GetMessageAttachments(ctx context.Context, messageID string) ([]domain.Attachment, error) {
	return s.store.GetMessageAttachments(ctx, messageID)
}

func (s *Service) GetMessageFile(ctx context.Context, companyID, messageID, attachmentID string) (domain.Attachment, []byte, error) {
	msgCompany, err := s.store.GetMessageCompany(ctx, messageID)
	if err != nil {
		return domain.Attachment{}, nil, err
	}
	if companyID != msgCompany {
		return domain.Attachment{}, nil, domain.ErrUnauthorized
	}
	att, err := s.store.GetAttachment(ctx, attachmentID)
	if err != nil {
		return domain.Attachment{}, nil, err
	}
	if att.MessageID != messageID {
		return domain.Attachment{}, nil, domain.ErrNotFound
	}
	data, _, err := s.objects.Get(ctx, att.ObjectKey)
	if err != nil {
		return domain.Attachment{}, nil, fmt.Errorf("read inbound attachment object: %w", err)
	}
	return att, data, nil
}

func (s *Service) ListDeliveries(ctx context.Context, limit int) ([]domain.MessageSummary, error) {
	return s.store.ListDeliveries(ctx, limit)
}

type rawAttachment struct {
	FileName    string `json:"file_name"`
	Content     string `json:"content"`
	ContentType string `json:"content_type"`
	URL         string `json:"url"`
	ContentID   string `json:"content_id"`
}

type rawWebhook struct {
	Envelope struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"envelope"`
	Headers            json.RawMessage `json:"headers"`
	Subject            string          `json:"subject"`
	Plain              string          `json:"plain"`
	HTML               string          `json:"html"`
	MessageID          string          `json:"message_id"`
	Attachments        []rawAttachment `json:"attachments"`
	AttachmentQuantity int             `json:"attachment_quantity"`
}

const maxAttachmentBytes = 20 << 20

func (s *Service) parseWebhookPayload(rawPayload []byte) (rawWebhook, error) {
	if len(rawPayload) > 32<<20 {
		return rawWebhook{}, domain.ErrPayloadTooLarge
	}

	var mail rawWebhook
	if err := json.Unmarshal(rawPayload, &mail); err != nil {
		return rawWebhook{}, fmt.Errorf("parse inbound webhook: %w: %v", domain.ErrInvalidPayload, err)
	}
	return mail, nil
}

func (s *Service) resolveProviderMessageID(mail rawWebhook) string {
	if id := strings.TrimSpace(mail.MessageID); id != "" {
		return id
	}
	if id := messageIDFromHeaders(mail.Headers); strings.TrimSpace(id) != "" {
		return id
	}
	return generateFallbackID()
}

func (s *Service) resolveMessageSubject(mail rawWebhook) string {
	if s := subjectFromHeaders(mail.Headers); s != "" {
		return s
	}
	if mail.Subject != "" {
		return mail.Subject
	}
	return ""
}

func (s *Service) IngestWebhook(ctx context.Context, rawPayload []byte) (domain.MessageSummary, error) {
	mail, err := s.parseWebhookPayload(rawPayload)
	if err != nil {
		return domain.MessageSummary{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	providerID := s.resolveProviderMessageID(mail)
	msg, err := s.ingest(ctx, mail, providerID)
	if errors.Is(err, domain.ErrAlreadyExists) {
		return domain.MessageSummary{}, nil
	}
	return msg, err
}

func (s *Service) ingest(ctx context.Context, mail rawWebhook, providerID string) (domain.MessageSummary, error) {
	exists, err := s.store.MessageExists(ctx, providerID)
	if err != nil {
		return domain.MessageSummary{}, err
	}
	if exists {
		return domain.MessageSummary{}, nil
	}

	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		return domain.MessageSummary{}, err
	}
	if !settings.Enabled {
		s.store.IncrWebhookCount(ctx, true)
		return domain.MessageSummary{}, fmt.Errorf("inbound reception is disabled")
	}

	subject := s.resolveMessageSubject(mail)
	bodyText, bodyHTML := resolveMessageBody(mail)

	inbound, err := s.store.GetCompanyByAllowedSender(ctx, mail.Envelope.From)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return s.saveMinimalMessage(ctx, providerID, subject, bodyText, bodyHTML, mail, domain.StatusErrorUnknownAddress, "unknown_address")
		}
		return domain.MessageSummary{}, err
	}

	msgID := generateID()
	attachments, bodies, err := prepareAttachments(inbound.CompanyID, msgID, providerID, mail.Attachments)
	if err != nil {
		if errors.Is(err, domain.ErrAttachmentTooLarge) {
			return s.saveMinimalMessage(ctx, providerID, subject, bodyText, bodyHTML, mail, domain.StatusErrorTooLarge, "too_large")
		}
		return domain.MessageSummary{}, err
	}

	if len(attachments) == 0 {
		errorCode := "no_attachments"
		if len(filterAttachments(mail.Attachments)) > 0 {
			errorCode = "invalid_attachments"
		}
		return s.saveMinimalMessage(ctx, providerID, subject, bodyText, bodyHTML, mail, domain.StatusErrorNoAttachments, errorCode)
	}

	var totalBytes int64
	for _, att := range attachments {
		totalBytes += att.Size
	}

	msg := domain.MessageSummary{
		ID:                msgID,
		ProviderMessageID: providerID,
		Subject:           subject,
		EnvelopeFrom:      mail.Envelope.From,
		EnvelopeTo:        mail.Envelope.To,
		ReceivedAt:        time.Now().UTC(),
		CompanyID:         inbound.CompanyID,
		Status:            domain.StatusReceived,
		AttachmentCount:   int32(len(attachments)), // #nosec G115 -- count is bounded by the 32MiB webhook payload
		TotalBytes:        totalBytes,
		BodyText:          bodyText,
		BodyHTML:          bodyHTML,
	}
	putObjects := func(ctx context.Context) error {
		for i, att := range attachments {
			if err := s.objects.Put(ctx, att.ObjectKey, bytes.NewReader(bodies[i]), att.Size, att.ContentType); err != nil {
				return fmt.Errorf("store inbound attachment object: %w", err)
			}
		}
		return nil
	}
	if err := s.store.SaveMessage(ctx, msg, attachments, putObjects); err != nil {
		return domain.MessageSummary{}, err
	}
	s.store.IncrWebhookCount(ctx, false)
	return msg, nil
}

func prepareAttachments(companyID, msgID, providerID string, attachments []rawAttachment) ([]domain.Attachment, [][]byte, error) {
	var metadata []domain.Attachment
	var bodies [][]byte
	providerHash := sha256.Sum256([]byte(providerID))
	for i, att := range filterAttachments(attachments) {
		data, err := base64.StdEncoding.DecodeString(att.Content)
		if err != nil {
			continue
		}
		if int64(len(data)) > maxAttachmentBytes {
			return nil, nil, domain.ErrAttachmentTooLarge
		}
		objectKey := fmt.Sprintf("inbound/%s/%x/%d-%x", companyID, providerHash, i, sha256.Sum256(data))
		metadata = append(metadata, domain.Attachment{
			ID: generateID(), MessageID: msgID, Name: att.FileName,
			ContentType: contentType(att.FileName, att.ContentType), Size: int64(len(data)), ObjectKey: objectKey,
		})
		bodies = append(bodies, data)
	}
	return metadata, bodies, nil
}

func (s *Service) saveMinimalMessage(ctx context.Context, providerID, subject, _, _ string, mail rawWebhook, status domain.InboundStatus, errorCode string) (domain.MessageSummary, error) {
	msg := domain.MessageSummary{
		ID:                generateID(),
		ProviderMessageID: providerID,
		Subject:           subject,
		EnvelopeFrom:      mail.Envelope.From,
		EnvelopeTo:        mail.Envelope.To,
		ReceivedAt:        time.Now().UTC(),
		Status:            status,
		ErrorCode:         errorCode,
	}

	if err := s.store.SaveMessage(ctx, msg, nil, nil); err != nil {
		return domain.MessageSummary{}, err
	}
	s.store.IncrWebhookCount(ctx, true)
	return msg, nil
}

func resolveMessageBody(mail rawWebhook) (string, string) {
	plain, html := mail.Plain, mail.HTML
	var fields map[string]any
	if err := json.Unmarshal(mail.Headers, &fields); err == nil {
		if plain == "" {
			plain = headerValue(fields, "plain", "text", "text_plain")
		}
		if html == "" {
			html = headerValue(fields, "html", "text_html")
		}
	}
	return plain, html
}

func headerValue(fields map[string]any, names ...string) string {
	for key, value := range fields {
		for _, name := range names {
			if strings.EqualFold(key, name) {
				if text, ok := value.(string); ok {
					return text
				}
			}
		}
	}
	return ""
}

func messageIDFromHeaders(headers json.RawMessage) string {
	var h map[string]any
	if err := json.Unmarshal(headers, &h); err != nil {
		return ""
	}
	for k, v := range h {
		if !strings.EqualFold(k, "message_id") && !strings.EqualFold(k, "message-id") {
			continue
		}
		if s, ok := v.(string); ok {
			return strings.TrimSpace(s)
		}
		if values, ok := v.([]any); ok && len(values) > 0 {
			if s, ok := values[0].(string); ok {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func subjectFromHeaders(headers json.RawMessage) string {
	var h map[string]any
	if err := json.Unmarshal(headers, &h); err != nil {
		return ""
	}
	for k, v := range h {
		if !strings.EqualFold(k, "subject") {
			continue
		}
		switch t := v.(type) {
		case string:
			return t
		case []any:
			if len(t) > 0 {
				if s, ok := t[0].(string); ok {
					return s
				}
			}
		}
	}
	return ""
}

func filterAttachments(raw []rawAttachment) []rawAttachment {
	var out []rawAttachment
	for _, a := range raw {
		name := strings.TrimSpace(a.FileName)
		if name == "" || a.Content == "" {
			continue
		}
		out = append(out, a)
	}
	return out
}

func contentType(name, declared string) string {
	if declared != "" {
		return declared
	}
	if i := strings.LastIndex(name, "."); i >= 0 {
		ct := mime.TypeByExtension(strings.ToLower(name[i:]))
		if ct != "" {
			if idx := strings.Index(ct, ";"); idx >= 0 {
				ct = strings.TrimSpace(ct[:idx])
			}
			return ct
		}
	}
	return "application/octet-stream"
}

func generateID() string {
	return uuid.New().String()
}

func generateFallbackID() string {
	return "msg-" + uuid.New().String()
}
