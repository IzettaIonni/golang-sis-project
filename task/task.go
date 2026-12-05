package task

import (
	"errors"

	"sis/analyzer"
)

type Status string

const (
	StatusPending    Status = "pending"
	StatusQueued     Status = "queued"
	StatusProcessing Status = "processing"
	StatusCompleted  Status = "completed"
	StatusFailed     Status = "failed"
)

var (
	ErrNotFound          = errors.New("task not found")
	ErrInvalidTransition = errors.New("invalid status transition")
)

type Task struct {
	ID       int             `json:"id"`
	Text     string          `json:"text"`
	Status   Status          `json:"status"`
	Result   analyzer.Result `json:"result,omitzero"`
	Error    string          `json:"error,omitempty"`
	WorkerID int             `json:"worker_id,omitempty"`
}
