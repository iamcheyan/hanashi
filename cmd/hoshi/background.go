package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

type backgroundProgress struct {
	Label string
	Done  int64
	Total int64
}

// backgroundKind selects how a job's progress is worded in the status bar.
type backgroundKind int

const (
	backgroundDownload backgroundKind = iota
	backgroundItems
)

type backgroundJob struct {
	ID       string
	Label    string
	Marker   string
	Kind     backgroundKind
	Progress backgroundProgress
	Finished bool
	Result   any
	Err      error
	complete func(any, error) string
	done     chan struct{}
}

type backgroundRun func(context.Context, func(string, int64, int64)) (any, error)

type backgroundManager struct {
	mu       sync.Mutex
	jobs     map[string]*backgroundJob
	cancels  map[string]context.CancelFunc
	wait     sync.WaitGroup
	closed   bool
	finished []backgroundJob
}

func newBackgroundManager() *backgroundManager {
	return &backgroundManager{jobs: make(map[string]*backgroundJob), cancels: make(map[string]context.CancelFunc)}
}

func (m *backgroundManager) Start(id, label string, run backgroundRun, complete func(any, error) string) bool {
	return m.start(id, label, backgroundDownload, "↓", run, complete)
}

// StartItems starts a job whose progress counts items instead of bytes.
func (m *backgroundManager) StartItems(id, label string, run backgroundRun, complete func(any, error) string) bool {
	return m.start(id, label, backgroundItems, "✶", run, complete)
}

func (m *backgroundManager) start(id, label string, kind backgroundKind, marker string, run backgroundRun, complete func(any, error) string) bool {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false
	}
	if existing := m.jobs[id]; existing != nil && !existing.Finished {
		m.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancels[id] = cancel
	job := &backgroundJob{
		ID: id, Label: label, Marker: marker, Kind: kind,
		Progress: backgroundProgress{Label: label}, complete: complete,
		done: make(chan struct{}),
	}
	m.jobs[id] = job
	m.wait.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.wait.Done()
		result, err := run(ctx, func(label string, done, total int64) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if current := m.jobs[id]; current != nil && !current.Finished {
				current.Progress = backgroundProgress{Label: label, Done: max(0, done), Total: max(0, total)}
			}
		})
		m.mu.Lock()
		if current := m.jobs[id]; current != nil {
			current.Finished, current.Result, current.Err = true, result, err
			close(current.done)
			m.finished = append(m.finished, *current)
		}
		delete(m.cancels, id)
		m.mu.Unlock()
	}()
	return true
}

func (m *backgroundManager) Active() []backgroundJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	jobs := make([]backgroundJob, 0, len(m.jobs))
	for _, job := range m.jobs {
		if !job.Finished {
			jobs = append(jobs, *job)
		}
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].ID < jobs[j].ID })
	return jobs
}

// Status reports one job and whether it is known at all.
func (m *backgroundManager) Status(id string) (backgroundJob, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job := m.jobs[id]
	if job == nil {
		return backgroundJob{}, false
	}
	return *job, true
}

func (m *backgroundManager) Cancel(id string) {
	m.mu.Lock()
	cancel := m.cancels[id]
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *backgroundManager) CancelAndWait(id string) {
	m.mu.Lock()
	cancel := m.cancels[id]
	job := m.jobs[id]
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if job != nil {
		<-job.done
	}
}

// Consume drops a queued completion message, so a caller that already reported
// the outcome itself does not repeat it on the next idle poll.
func (m *backgroundManager) Consume(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.finished[:0]
	consumed := false
	for _, job := range m.finished {
		if job.ID == id {
			consumed = true
			continue
		}
		kept = append(kept, job)
	}
	m.finished = kept
	return consumed
}

func (m *backgroundManager) TakeFinished() []backgroundJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	jobs := m.finished
	m.finished = nil
	return jobs
}

func (m *backgroundManager) Close() {
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		for _, cancel := range m.cancels {
			cancel()
		}
	}
	m.mu.Unlock()
	m.wait.Wait()
}

func (a *app) startBackground(id, label string, run backgroundRun, complete func(any, error) string) {
	if a.downloads == nil {
		a.downloads = newBackgroundManager()
	}
	if !a.downloads.Start(id, label, run, complete) {
		a.line(a.tr("该下载已在进行中。", "That download is already in progress.", "このダウンロードはすでに進行中です。"))
		return
	}
	a.line(a.tr("已在后台开始下载，你可以继续输入或聊天。", "Download started in the background. You can keep typing and chatting.", "バックグラウンドでダウンロードを開始しました。入力や会話を続けられます。"))
}

func (a *app) waitForBackground(id string) error {
	line := a.newTransientLine()
	defer line.Clear()
	ticker := time.NewTicker(120 * time.Millisecond)
	defer ticker.Stop()
	for {
		job, ok := a.downloads.Status(id)
		if !ok {
			return fmt.Errorf("download %s was not started", id)
		}
		if job.Finished {
			a.downloads.Consume(id)
			if job.complete != nil {
				if message := job.complete(job.Result, job.Err); message != "" {
					a.line(message)
				}
			}
			return job.Err
		}
		line.Set(backgroundJobStatus(job))
		<-ticker.C
	}
}

func (a *app) backgroundStatus(width int) string {
	if a.downloads == nil {
		return ""
	}
	jobs := a.downloads.Active()
	if len(jobs) == 0 {
		return ""
	}
	job := jobs[0]
	if len(jobs) > 1 {
		job.Label = fmt.Sprintf("%s (+%d)", job.Label, len(jobs)-1)
	}
	return backgroundJobStatus(job)
}

func backgroundJobStatus(job backgroundJob) string {
	progress := job.Progress
	status := progress.Label
	if progress.Total > 0 {
		percent := min(100, int(progress.Done*100/progress.Total))
		if job.Kind == backgroundItems {
			status = fmt.Sprintf("%s · %d%% · %d/%d", status, percent, progress.Done, progress.Total)
		} else {
			status = fmt.Sprintf("%s · %d%% · %s / %s", status, percent, downloadBytes(progress.Done), downloadBytes(progress.Total))
		}
	}
	marker := job.Marker
	if marker == "" {
		marker = "↓"
	}
	return marker + " " + status
}

func downloadBytes(value int64) string {
	const unit = 1024
	if value < unit {
		return fmt.Sprintf("%d B", value)
	}
	div, exp := int64(unit), 0
	for n := value / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(value)/float64(div), "KMGTPE"[exp])
}

func (a *app) pollBackground() string {
	if a.downloads == nil {
		return ""
	}
	var messages []string
	for _, job := range a.downloads.TakeFinished() {
		message := ""
		if job.complete != nil {
			message = job.complete(job.Result, job.Err)
		}
		if message == "" {
			if job.Err != nil {
				message = fmt.Sprintf("%s failed: %v", job.Label, job.Err)
			} else {
				message = job.Label + " complete"
			}
		}
		messages = append(messages, message)
	}
	return strings.Join(messages, "\n")
}
