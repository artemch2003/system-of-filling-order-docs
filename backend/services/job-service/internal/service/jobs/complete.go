package jobs

import (
	"context"
	"time"

	"order-fill/backend/services/job-service/internal/domain"
)

func (s *Service) Complete(ctx context.Context, jobID string, report domain.Report, files []domain.FileRef, finalizeAttempt int64) error {
	job, err := s.store.Get(ctx, jobID)
	if err != nil {
		return domain.ErrNotFound
	}
	previousUpdate := job.UpdatedAt
	workbookTask := job.Type.IsWorkbookTask()
	if workbookTask {
		if finalizeAttempt == 0 && job.Status != domain.StatusProcessing ||
			finalizeAttempt != 0 && !isCurrentWorkbookFinalize(job, finalizeAttempt) {
			return domain.ErrConflict
		}
		job.ErrorMessage = ""
	}
	if job.Status == domain.StatusFinalizing || job.Status == domain.StatusCompleted {
		job.Status = domain.StatusCompleted
	} else {
		job.Status = domain.StatusNeedsReview
	}
	if files != nil {
		job.OutputFiles = files
	}
	now := s.now().UTC()
	if workbookTask {
		job.UpdatedAt = nextWorkbookUpdate(now, previousUpdate)
		if err := s.store.SaveReport(ctx, jobID, report); err != nil {
			return err
		}
		return s.store.UpdateCurrent(ctx, job, previousUpdate)
	}
	job.UpdatedAt = now
	if err := s.store.Update(ctx, job); err != nil {
		return err
	}
	return s.store.SaveReport(ctx, jobID, report)
}

func (s *Service) Fail(ctx context.Context, jobID, message string) error {
	job, err := s.store.Get(ctx, jobID)
	if err != nil {
		return domain.ErrNotFound
	}
	job.Fail(message, s.now())
	return s.store.Update(ctx, job)
}

func (s *Service) GetReport(ctx context.Context, actor domain.Actor, jobID string) (domain.Report, error) {
	if _, err := s.Get(ctx, actor, jobID); err != nil {
		return domain.Report{}, err
	}
	return s.store.GetReport(ctx, jobID)
}

func (s *Service) UpdateProgress(ctx context.Context, jobID string, status domain.Status, message string, progress float64, finalizeAttempt int64) error {
	job, err := s.store.Get(ctx, jobID)
	if err != nil {
		return domain.ErrNotFound
	}
	now := s.now().UTC()
	workbookTask := job.Type.IsWorkbookTask()
	previousUpdate := job.UpdatedAt
	if workbookTask {
		switch status {
		case domain.StatusProcessing:
			if job.Status != domain.StatusQueued && job.Status != domain.StatusProcessing {
				return domain.ErrConflict
			}
		case domain.StatusFinalizing:
			if !isCurrentWorkbookFinalize(job, finalizeAttempt) {
				return domain.ErrConflict
			}
			return nil
		case domain.StatusNeedsReview:
			if !isCurrentWorkbookFinalize(job, finalizeAttempt) {
				return domain.ErrConflict
			}
			job.ErrorMessage = message
		default:
			return domain.ErrInvalid
		}
		now = nextWorkbookUpdate(now, previousUpdate)
	}
	if status != "" {
		job.Status = status
	}
	job.Progress = progress
	job.ProgressMessage = message
	job.UpdatedAt = now
	if workbookTask {
		return s.store.UpdateCurrent(ctx, job, previousUpdate)
	}
	return s.store.Update(ctx, job)
}

func isCurrentWorkbookFinalize(job domain.Job, finalizeAttempt int64) bool {
	return job.Status == domain.StatusFinalizing && finalizeAttempt != 0 && job.UpdatedAt.UnixMicro() == finalizeAttempt
}

func nextWorkbookUpdate(now, previous time.Time) time.Time {
	return time.UnixMicro(max(now.UnixMicro(), previous.UnixMicro()+1)).UTC()
}
