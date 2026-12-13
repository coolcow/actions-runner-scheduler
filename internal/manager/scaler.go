package manager

import (
	"context"
	"fmt"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"
)

// Acquirer acquires jobs for a scale set (scaleset.MessageSessionClient in production).
type Acquirer interface {
	AcquireJobs(ctx context.Context, requestIDs []int64) ([]int64, error)
}

// ClassScaler is the listener.Scaler of one class: it acquires the class's jobs and hands the
// demand to the manager, which alone decides when a runner starts.
type ClassScaler struct {
	Manager  *Manager
	Class    string
	Acquirer Acquirer
}

var _ listener.Scaler = (*ClassScaler)(nil)

// Scale handles one message. Acquiring is idempotent, so a redelivered message is harmless; the
// rest of the message reaches the manager in one piece (Manager.Message).
func (c *ClassScaler) Scale(ctx context.Context, msg *scaleset.RunnerScaleSetMessage) error {
	if msg == nil {
		return nil
	}
	if len(msg.JobAvailableMessages) > 0 {
		ids := make([]int64, 0, len(msg.JobAvailableMessages))
		for _, j := range msg.JobAvailableMessages {
			ids = append(ids, j.RunnerRequestID)
		}
		if _, err := c.Acquirer.AcquireJobs(ctx, ids); err != nil {
			return fmt.Errorf("acquire jobs: %w", err)
		}
	}
	log := c.Manager.log.With("class", c.Class)
	var queued []JobQueued
	for _, j := range msg.JobAvailableMessages {
		log.Info("job available", "job", j.JobDisplayName, "run", j.WorkflowRunID, "request", j.RunnerRequestID)
		queued = append(queued, JobQueued{Request: j.RunnerRequestID, QueuedAt: j.QueueTime})
	}
	if len(queued) > 0 {
		c.Manager.Queued(c.Class, queued)
	}
	var started []JobStart
	for _, j := range msg.JobStartedMessages {
		log.Info("job started", "job", j.JobDisplayName, "run", j.WorkflowRunID, "runner", j.RunnerName)
		started = append(started, JobStart{Runner: j.RunnerName, Job: jobOf(j.JobMessageBase), Request: j.RunnerRequestID})
	}
	var ended []JobEnd
	for _, j := range msg.JobCompletedMessages {
		log.Info("job completed", "job", j.JobDisplayName, "run", j.WorkflowRunID, "runner", j.RunnerName,
			"result", j.Result)
		ended = append(ended, JobEnd{Runner: j.RunnerName, Job: jobOf(j.JobMessageBase), Result: j.Result,
			Request: j.RunnerRequestID})
	}
	if len(started) > 0 || len(ended) > 0 || msg.Statistics != nil {
		c.Manager.Message(ctx, c.Class, started, ended, msg.Statistics)
	}
	return nil
}
