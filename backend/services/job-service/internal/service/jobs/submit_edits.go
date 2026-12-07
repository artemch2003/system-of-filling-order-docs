package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"order-fill/backend/services/job-service/internal/domain"
	"order-fill/backend/services/job-service/internal/queue"
)

func (s *Service) SubmitEditsWithPricing(ctx context.Context, actor domain.Actor, jobID string, edits []domain.Edit, includeBlankStocks bool, replacePricing bool, pricing ...domain.BudgetPricing) (domain.Job, error) {
	job, err := s.Get(ctx, actor, jobID)
	if err != nil {
		return domain.Job{}, err
	}
	if !job.CanAcceptEdits() {
		return domain.Job{}, domain.ErrConflict
	}
	from := job.Status
	previousUpdate := job.UpdatedAt
	now := s.now().UTC()
	var finalizeAttempt int64
	workbookTask := job.Type.IsWorkbookTask()
	if workbookTask {
		now = nextWorkbookUpdate(now, previousUpdate)
		finalizeAttempt = now.UnixMicro()
	}
	job.Status = domain.StatusFinalizing
	job.UpdatedAt = now
	if workbookTask {
		err = s.store.UpdateCurrent(ctx, job, previousUpdate)
	} else {
		err = s.store.CompareAndSwapStatus(ctx, job.ID, from, job.Status, now)
	}
	if err != nil {
		return domain.Job{}, err
	}
	queueEdits := make([]queue.Edit, 0, len(edits))
	for _, edit := range edits {
		queueEdits = append(queueEdits, queue.Edit{Key: edit.RowKey, Field: edit.Field, Value: edit.Value, Comment: edit.Comment})
	}
	if err := s.publisher.Publish(ctx, queue.Message{
		Version:               queue.Version,
		FinalizeAttemptMicros: finalizeAttempt,
		JobID:                 job.ID,
		Type:                  string(job.Type),
		Stage:                 "finalize",
		MatchingMode:          string(job.MatchingMode),
		CompanyID:             job.CompanyID,
		Inputs:                queueInputs(append(append([]domain.FileRef{}, job.InputFiles...), job.OutputFiles...)),
		Edits:                 queueEdits,
		IncludeBlankStocks:    includeBlankStocks,
		BudgetPricing:         pricing, ReplaceBudgetPricing: replacePricing,
	}); err != nil {
		rollbackTime := s.now().UTC()
		if workbookTask {
			rollbackTime = nextWorkbookUpdate(rollbackTime, job.UpdatedAt)
			job.Status = from
			job.UpdatedAt = rollbackTime
			rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if rollbackErr := s.store.UpdateCurrent(rollbackCtx, job, now); rollbackErr != nil && !errors.Is(rollbackErr, domain.ErrConflict) {
				err = errors.Join(err, fmt.Errorf("restore workbook job after publish failure: %w", rollbackErr))
			}
		} else {
			_ = s.store.CompareAndSwapStatus(ctx, job.ID, domain.StatusFinalizing, from, rollbackTime)
		}
		return domain.Job{}, err
	}
	return job, nil
}

func (s *Service) SubmitEdits(ctx context.Context, actor domain.Actor, jobID string, edits []domain.Edit, includeBlankStocks bool, pricing ...domain.BudgetPricing) (domain.Job, error) {
	return s.SubmitEditsWithPricing(ctx, actor, jobID, edits, includeBlankStocks, len(pricing) > 0, pricing...)
}
