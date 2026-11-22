package restorer

import "sync"

// recordingProgress is a ProgressReporter that records, by name, the action
// reported for each item once all its bytes are written (ActionFileUnchanged
// for a skipped one), and the items reported deleted (BackOtter's tests; ui/restore's Progress, which they
// used before 0.20.0, now imports the restorer).
type recordingProgress struct {
	mu      sync.Mutex
	written map[string]uint64
	actions map[string]ItemAction
	deleted []string
}

var _ ProgressReporter = (*recordingProgress)(nil)

func (p *recordingProgress) AddFile(uint64) {}

func (p *recordingProgress) AddProgress(name string, action ItemAction, bytesWrittenPortion, bytesTotal uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.written == nil {
		p.written = make(map[string]uint64)
		p.actions = make(map[string]ItemAction)
	}
	p.written[name] += bytesWrittenPortion
	if p.written[name] == bytesTotal {
		delete(p.written, name)
		p.actions[name] = action
	}
}

// AddSkippedFile records ActionFileUnchanged, as ui/restore's Progress
// reports a skipped file.
func (p *recordingProgress) AddSkippedFile(name string, _ uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.actions == nil {
		p.written = make(map[string]uint64)
		p.actions = make(map[string]ItemAction)
	}
	p.actions[name] = ActionFileUnchanged
}

func (p *recordingProgress) ReportDeletion(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deleted = append(p.deleted, name)
}
