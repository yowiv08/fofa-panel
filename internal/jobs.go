package backend

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"
)

type jobWork func(context.Context, func(string, string)) (*SearchResult, map[string]any, error)
type runningJob struct {
	id, requestHash string
	ctx             context.Context
	cancel          context.CancelFunc
	done            chan struct{}
	ready           chan struct{}
	started         bool
}

type jobContextKey struct{}

const searchTimeout = 3 * time.Minute

type jobRunner struct {
	mu      sync.Mutex
	store   *Store
	ctx     context.Context
	cancel  context.CancelFunc
	active  map[string]*runningJob
	queue   []*runningJob
	running int
	wg      sync.WaitGroup
	closed  bool
}

func newJobRunner(store *Store) *jobRunner {
	ctx, cancel := context.WithCancel(context.Background())
	return &jobRunner{store: store, ctx: ctx, cancel: cancel, active: map[string]*runningJob{}}
}

func (r *jobRunner) start(kind, accountID, requestHash, idempotency string, work jobWork) (Job, bool, error) {
	return r.startAvailable(kind, []string{accountID}, requestHash, idempotency, work)
}

// Selection and reservation happen under the same lock for both HTTP surfaces.
func (r *jobRunner) startAvailable(kind string, candidates []string, requestHash, idempotency string, work jobWork) (Job, bool, error) {
	return r.startWithTokenRequest(kind, candidates, requestHash, idempotency, work, "")
}

func (r *jobRunner) startWithTokenRequest(kind string, candidates []string, requestHash, idempotency string, work jobWork, reservationID string) (Job, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return Job{}, false, NewError(503, "shutting_down", "后端正在关闭")
	}
	state := r.store.Snapshot()
	if idempotency != "" {
		hash := Fingerprint(idempotency)
		for _, job := range state.Jobs {
			if job.IdempotencyHash != hash {
				continue
			}
			if job.RequestHash != requestHash || job.Kind != kind {
				return Job{}, false, NewError(409, "idempotency_conflict", "同一 Idempotency-Key 已用于其他请求")
			}
			if err := r.store.attachTokenRequest(reservationID, job.ID); err != nil {
				return Job{}, false, err
			}
			return job, true, nil
		}
	}
	for accountID, running := range r.active {
		current, exists := state.Jobs[running.id]
		if !exists || current.Terminal() {
			delete(r.active, accountID)
		} else {
			if running.requestHash == requestHash {
				if err := r.store.attachTokenRequest(reservationID, current.ID); err != nil {
					return Job{}, false, err
				}
				return current, true, nil
			}
		}
	}
	var accountID string
	for _, id := range candidates {
		if _, busy := r.active[id]; !busy {
			accountID = id
			break
		}
	}
	if accountID == "" {
		return Job{}, false, NewError(409, "account_busy", "可用账号正在执行其他任务，请稍后重试")
	}
	now := time.Now().UTC()
	job := Job{ID: NewID(), Kind: kind, AccountID: accountID, Status: "queued", Stage: "queued", Message: "等待后台执行", CreatedAt: now, UpdatedAt: now, RequestHash: requestHash}
	if idempotency != "" {
		job.IdempotencyHash = Fingerprint(idempotency)
	}
	if err := r.store.saveNewJob(job, reservationID); err != nil {
		return Job{}, false, err
	}
	r.enqueueLocked(job, work)
	r.dispatchLocked()
	return job, false, nil
}

// Queued jobs reserve their account, but do not consume a global execution slot.
// A limit of zero starts every waiting job. Lowering it lets active work finish.
func (r *jobRunner) enqueueLocked(job Job, work jobWork) {
	ctx, cancel := context.WithCancel(r.ctx)
	running := &runningJob{id: job.ID, requestHash: job.RequestHash, ctx: ctx, cancel: cancel, done: make(chan struct{}), ready: make(chan struct{})}
	r.active[job.AccountID] = running
	r.queue = append(r.queue, running)
	r.wg.Add(1)
	go r.execute(context.WithValue(ctx, jobContextKey{}, job.ID), job, work, running)
}

func (r *jobRunner) dispatchLocked() {
	if r.closed {
		return
	}
	limit := r.store.taskLimit()
	for len(r.queue) > 0 && (limit == 0 || r.running < limit) {
		next := r.queue[0]
		r.queue[0] = nil
		r.queue = r.queue[1:]
		if next.ctx.Err() != nil {
			continue
		}
		next.started = true
		r.running++
		close(next.ready)
	}
}

func (r *jobRunner) dispatchQueued() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dispatchLocked()
}

func (r *jobRunner) execute(ctx context.Context, job Job, work jobWork, running *runningJob) {
	defer r.wg.Done()
	defer running.cancel()
	defer func() {
		r.mu.Lock()
		if running.started {
			r.running--
		} else {
			r.queue = slices.DeleteFunc(r.queue, func(item *runningJob) bool { return item == running })
		}
		for accountID, current := range r.active {
			if current.id == job.ID {
				delete(r.active, accountID)
			}
		}
		close(running.done)
		r.dispatchLocked()
		r.mu.Unlock()
	}()
	var result *SearchResult
	var summary map[string]any
	var workErr error
	// Panics become a terminal job instead of leaving an account locked forever.
	func() {
		defer func() {
			if recover() != nil {
				workErr = NewError(500, "internal_error", "任务发生内部错误")
			}
		}()
		select {
		case <-running.ready:
		case <-ctx.Done():
			workErr = ctx.Err()
			return
		}
		if ctx.Err() != nil {
			workErr = ctx.Err()
			return
		}
		timeout := searchTimeout
		if job.Kind == "login" {
			timeout = 5 * time.Minute
		}
		ctx, cancelWork := context.WithTimeout(ctx, timeout)
		defer cancelWork()
		progress := func(stage, message string) {
			_ = r.store.Update(func(s *State) error {
				j, ok := s.Jobs[job.ID]
				if !ok {
					return nil
				}
				j.Status, j.Stage, j.Message, j.UpdatedAt = "running", stage, message, time.Now().UTC()
				s.Jobs[job.ID] = j
				return nil
			})
		}
		progress("starting", "后台任务已开始")
		result, summary, workErr = work(ctx, progress)
		if ctx.Err() != nil {
			workErr = ctx.Err()
		}
		if workErr == nil && result != nil {
			workErr = r.store.SaveResult(job.ID, result)
			if workErr == nil {
				summary = resultSummary(job.ID, result)
			}
		}
	}()
	if err := r.store.Update(func(s *State) error {
		j, ok := s.Jobs[job.ID]
		if !ok {
			return nil
		}
		now := time.Now().UTC()
		j.UpdatedAt, j.FinishedAt = now, &now
		if workErr == nil {
			j.Status, j.Stage, j.Message, j.Result = "succeeded", "complete", "任务完成", summary
		} else {
			j.Status, j.Stage = "failed", "failed"
			if errors.Is(workErr, context.Canceled) {
				j.Status, j.Stage = "cancelled", "cancelled"
			}
			j.Error = publicError(workErr)
			j.Message = j.Error.Message
		}
		s.Jobs[job.ID] = j
		return nil
	}); err != nil {
		slog.Error("save terminal task", "job_id", job.ID, "error", err)
	}
}

// An attempt may switch accounts only before any possibly billable request.
// The service decides that boundary; the runner moves the existing reservation.
func (r *jobRunner) switchAccount(jobID string, candidates []string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return "", NewError(503, "shutting_down", "后端正在关闭")
	}
	var oldID string
	var running *runningJob
	for id, job := range r.active {
		if job.id == jobID {
			oldID, running = id, job
			break
		}
	}
	if oldID == "" {
		return "", NewError(409, "cancelled", "任务已结束")
	}
	for _, id := range candidates {
		if _, busy := r.active[id]; busy {
			continue
		}
		if err := r.store.Update(func(state *State) error {
			a, ok := state.Accounts[id]
			if !ok || !a.sessionAllowed() || a.Session.AccessToken == "" {
				return NewError(409, "configuration_changed", "账号状态已变化")
			}
			j := state.Jobs[jobID]
			j.AccountID, j.UpdatedAt = id, time.Now().UTC()
			state.Jobs[jobID] = j
			return nil
		}); err != nil {
			return "", err
		}
		delete(r.active, oldID)
		r.active[id] = running
		return id, nil
	}
	return "", NewError(409, "account_busy", "其他可用账号正在执行任务，请稍后重试")
}

func (r *jobRunner) wait(ctx context.Context, id string) (Job, error) {
	r.mu.Lock()
	var done <-chan struct{}
	for _, running := range r.active {
		if running.id == id {
			done = running.done
			break
		}
	}
	r.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return Job{}, ctx.Err()
		}
	}
	j, ok := r.store.Snapshot().Jobs[id]
	if !ok {
		return Job{}, NewError(404, "job_not_found", "任务不存在")
	}
	if !j.Terminal() {
		return Job{}, NewError(500, "job_state", "任务状态未能保存")
	}
	if j.Error != nil {
		return j, j.Error
	}
	return j, nil
}

func publicError(err error) *Error {
	var typed *Error
	if errors.As(err, &typed) {
		return typed
	}
	if errors.Is(err, context.Canceled) {
		return NewError(409, "cancelled", "任务已取消；已提交的下载保留，可按原参数恢复")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Status: 504, Code: "timeout", Message: "任务执行超时；下载可按原参数恢复", Retryable: true}
	}
	return NewError(500, "internal_error", "后端操作失败，请检查服务日志或数据目录")
}

func (r *jobRunner) cancelJob(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, job := range r.active {
		if job.id == id {
			job.cancel()
			return true
		}
	}
	return false
}

func (r *jobRunner) cancelJobs(ids map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Cancel every selected context before a finished job can dispatch another
	// selected account from the queue.
	for _, job := range r.active {
		if ids[job.id] {
			job.cancel()
		}
	}
}

func (r *jobRunner) cancelAccount(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if job, ok := r.active[id]; ok {
		job.cancel()
	}
}

func (r *jobRunner) cancelAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, job := range r.active {
		job.cancel()
	}
}

func (r *jobRunner) close(ctx context.Context) error {
	r.mu.Lock()
	r.closed = true
	r.cancel()
	r.mu.Unlock()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("background tasks did not stop: %w", ctx.Err())
	}
}
