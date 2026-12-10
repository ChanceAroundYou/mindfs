// Package dispatchjob runs validated dispatch requests as daemon-side jobs.
//
// It exists for cross-node dispatch only: the target node owns the harness
// binaries, credentials and model catalog, so it must also own the preflight
// and the receipt. Jobs are asynchronous because a dispatch routinely outlives
// the agent gateway's 30s HTTP client timeout.
package dispatchjob

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"mindfs/internal/dispatch"
)

const (
	// DefaultTTL is how long a completed job stays queryable.
	DefaultTTL = 10 * time.Minute
	// MaxJobs bounds the in-memory store. Completed jobs are evicted first.
	MaxJobs = 100
	// MaxWait caps one long-poll.
	MaxWait = 20 * time.Second
)

type Request struct {
	Harness string `json:"harness"`
	Model   string `json:"model"`
	Prompt  string `json:"prompt"`
	RootID  string `json:"root_id,omitempty"`
	// Timeout is parsed from the request body as a Go duration string; it is
	// never echoed back in the receipt.
	Timeout string `json:"timeout,omitempty"`
	User    string `json:"user,omitempty"`
	Origin  string `json:"origin_node,omitempty"`
}

type Options struct {
	MindFSBaseURL string
	MindFSToken   string
	CallerToken   string
	// RootPath maps a target-side root id to its absolute path for the harness
	// working directory. nil means no root lookup is available.
	RootPath func(id string) (string, bool)
	// Registry overrides the harness adapters; nil uses dispatch.Registry(). The
	// in-process turn engine swaps the mindfs adapter here, and tests use it as
	// their seam.
	Registry map[string]dispatch.Adapter
	Now      func() time.Time
}

type JobView struct {
	JobID     string          `json:"job_id"`
	Status    string          `json:"status"`
	ExitCode  int             `json:"exit_code"`
	Receipt   json.RawMessage `json:"receipt,omitempty"`
	Error     string          `json:"error,omitempty"`
	Canceled  bool            `json:"canceled,omitempty"`
	StartedAt string          `json:"started_at,omitempty"`
	EndedAt   string          `json:"ended_at,omitempty"`
}

// reclaimGrace is how long a running job may exceed its own timeout before the
// store reclaims it. Executions normally end at the timeout themselves; this is
// the backstop for an adapter that ignores its context.
const reclaimGrace = 30 * time.Second

type job struct {
	id        string
	status    string
	exitCode  int
	receipt   json.RawMessage
	errText   string
	startedAt time.Time
	endedAt   time.Time
	done      chan struct{}
	doneOnce  sync.Once

	cancel    context.CancelFunc
	timeout   time.Duration
	canceled  bool
	finalized bool
}

type Service struct {
	opts  Options
	mu    sync.Mutex
	jobs  map[string]*job
	now   func() time.Time
	newID func() string
	ttl   time.Duration
	max   int
}

func NewService(opts Options) *Service {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Service{
		opts:  opts,
		jobs:  make(map[string]*job),
		now:   now,
		newID: randomID,
		ttl:   DefaultTTL,
		max:   MaxJobs,
	}
}

// NormalizeTimeout accepts an empty value (caller default) or a duration inside
// the same 1s..6h window dispatch.Parse enforces.
func NormalizeTimeout(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return dispatch.DefaultTimeout, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("timeout %q is not a Go duration", raw)
	}
	if d < time.Second || d > 6*time.Hour {
		return 0, errors.New("timeout must be between 1s and 6h")
	}
	return d, nil
}

func (s *Service) Submit(req Request) (JobView, error) {
	req.Harness = strings.TrimSpace(req.Harness)
	req.Model = strings.TrimSpace(req.Model)
	req.RootID = strings.TrimSpace(req.RootID)
	if req.Harness == "" || req.Model == "" {
		return JobView{}, errors.New("harness and model are required")
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return JobView{}, errors.New("prompt is required")
	}
	if strings.TrimSpace(req.Prompt) == "-" {
		return JobView{}, errors.New("remote dispatch needs inline prompt text; '-' is expanded by the origin")
	}
	timeout, err := NormalizeTimeout(req.Timeout)
	if err != nil {
		return JobView{}, err
	}
	workDir := ""
	if req.RootID != "" {
		path, ok := s.rootPath(req.RootID)
		if !ok {
			return JobView{}, fmt.Errorf("root %q is not registered on this node", req.RootID)
		}
		workDir = path
	}

	id := s.newID()
	ctx, cancel := context.WithCancel(context.Background())
	j := &job{
		id:        id,
		status:    "running",
		startedAt: s.now(),
		done:      make(chan struct{}),
		cancel:    cancel,
		timeout:   timeout,
	}
	s.mu.Lock()
	s.maintainLocked()
	if len(s.jobs) >= s.max {
		s.mu.Unlock()
		cancel()
		return JobView{}, fmt.Errorf("dispatch job limit reached (%d running or recent); retry after they finish", s.max)
	}
	s.jobs[id] = j
	s.mu.Unlock()
	go s.run(ctx, j, req, timeout, workDir)
	return s.view(j), nil
}

// Get returns a snapshot, optionally long-polling up to wait for completion.
func (s *Service) Get(id string, wait time.Duration) (JobView, bool) {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	s.maintainLocked()
	j, ok := s.jobs[id]
	s.mu.Unlock()
	if !ok {
		return JobView{}, false
	}
	if wait > MaxWait {
		wait = MaxWait
	}
	if wait > 0 {
		select {
		case <-j.done:
		case <-time.After(wait):
		}
	}
	return s.view(j), true
}

// Cancel asks a running job to stop. The context reaches the adapter (and from
// there the harness turn); the job still finishes through the normal path, so a
// canceled job keeps its receipt and exit code and stays a terminal "completed"
// job for clients. Cancel is a no-op for a finished job.
func (s *Service) Cancel(id string) (JobView, bool) {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	j, ok := s.jobs[id]
	if ok && !j.finalized {
		j.canceled = true
		if j.cancel != nil {
			j.cancel()
		}
	}
	s.mu.Unlock()
	if !ok {
		return JobView{}, false
	}
	return s.view(j), true
}

func (s *Service) run(ctx context.Context, j *job, req Request, timeout time.Duration, workDir string) {
	args := []string{req.Harness, req.Model, req.Prompt, "--timeout=" + timeout.String()}
	var stdout, stderr bytes.Buffer
	code := dispatch.Run(ctx, dispatch.Options{
		Args:   args,
		Stdin:  strings.NewReader(""),
		Stdout: &stdout,
		Stderr: &stderr,
		Globals: dispatch.Globals{
			Root:        req.RootID,
			CallerToken: s.opts.CallerToken,
		},
		Env: dispatch.DefaultEnv(),
		Adapter: dispatch.AdapterOptions{
			MindFSBaseURL: s.opts.MindFSBaseURL,
			MindFSRoot:    req.RootID,
			MindFSToken:   s.opts.MindFSToken,
			CallerToken:   s.opts.CallerToken,
			WorkDir:       workDir,
		},
		Registry: s.opts.Registry,
	})

	var receipt json.RawMessage
	trimmed := bytes.TrimSpace(stdout.Bytes())
	if len(trimmed) > 0 && json.Valid(trimmed) {
		receipt = append(json.RawMessage(nil), trimmed...)
	}
	errText := strings.TrimSpace(stderr.String())
	if receipt == nil && errText == "" {
		errText = "dispatch returned no receipt"
	}
	s.finish(j, code, receipt, errText)
}

// finish moves a job to its terminal state exactly once. A reclaimed orphan and
// its adapter's late return race here; the first one wins.
func (s *Service) finish(j *job, code int, receipt json.RawMessage, errText string) {
	s.mu.Lock()
	if j.finalized {
		s.mu.Unlock()
		return
	}
	j.finalized = true
	j.status = "completed"
	j.exitCode = code
	j.receipt = receipt
	if errText == "" && j.canceled {
		errText = "dispatch job canceled by caller"
	}
	j.errText = errText
	j.endedAt = s.now()
	s.mu.Unlock()
	j.doneOnce.Do(func() { close(j.done) })
}

func (s *Service) rootPath(id string) (string, bool) {
	if s.opts.RootPath == nil {
		return "", false
	}
	return s.opts.RootPath(id)
}

func (s *Service) view(j *job) JobView {
	s.mu.Lock()
	defer s.mu.Unlock()
	return JobView{
		JobID:     j.id,
		Status:    j.status,
		ExitCode:  j.exitCode,
		Receipt:   append(json.RawMessage(nil), j.receipt...),
		Error:     j.errText,
		Canceled:  j.canceled,
		StartedAt: j.startedAt.UTC().Format(time.RFC3339Nano),
		EndedAt:   formatOptional(j.endedAt),
	}
}

// maintainLocked drops expired completed jobs and reclaims running jobs that
// outlived their timeout by more than reclaimGrace. The store is bounded; a
// hung execution must not pin an entry forever.
func (s *Service) maintainLocked() {
	now := s.now()
	cutoff := now.Add(-s.ttl)
	for id, j := range s.jobs {
		if !j.endedAt.IsZero() && j.endedAt.Before(cutoff) {
			delete(s.jobs, id)
		}
	}
	for _, j := range s.jobs {
		if j.finalized || j.status != "running" || j.timeout <= 0 {
			continue
		}
		if now.Before(j.startedAt.Add(j.timeout + reclaimGrace)) {
			continue
		}
		if j.cancel != nil {
			j.cancel()
		}
		// finish() takes the lock itself, so collect and finish after the loop.
		s.finishLocked(j)
	}
	for len(s.jobs) >= s.max {
		var oldestID string
		var oldest time.Time
		for id, j := range s.jobs {
			if j.endedAt.IsZero() {
				continue
			}
			if oldestID == "" || j.endedAt.Before(oldest) {
				oldestID, oldest = id, j.endedAt
			}
		}
		if oldestID == "" {
			break
		}
		delete(s.jobs, oldestID)
	}
}

// finishLocked finalizes a reclaimed job. The caller holds s.mu.
func (s *Service) finishLocked(j *job) {
	if j.finalized {
		return
	}
	j.finalized = true
	j.status = "completed"
	j.exitCode = dispatch.ExitDispatchFailed
	j.errText = "dispatch job exceeded its timeout and was reclaimed"
	j.endedAt = s.now()
	j.doneOnce.Do(func() { close(j.done) })
}

func formatOptional(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func randomID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("job-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}
