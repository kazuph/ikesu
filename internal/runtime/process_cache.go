package runtime

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/kazuph/ikesu/internal/platform"
)

const foregroundJobCacheLifetime = 1500 * time.Millisecond

type foregroundCacheKey struct {
	shellPID, groupID   int
	shellCwd, leaderCwd string
	leaderName          string
}

type foregroundCache struct {
	mu     sync.Mutex
	key    foregroundCacheKey
	readAt time.Time
	job    platform.ForegroundJob
	// observed publishes the latest scanned job for readers that must not
	// wait behind a scan in progress (the app loop).
	observed atomic.Pointer[platform.ForegroundJob]
}

// ObservedForegroundJob returns the job of the latest completed foreground
// scan. It makes no system call and never waits for a scan in progress, so
// the app loop can call it on every screen-prompt scan. The value can lag a
// process change by one scan; callers use it only to decide whether to start
// work that verifies the process again off the loop.
func (p *Pane) ObservedForegroundJob() platform.ForegroundJob {
	if job := p.processCache.observed.Load(); job != nil {
		return *job
	}
	return platform.ForegroundJob{}
}

func (p *Pane) cachedForegroundJob() platform.ForegroundJob {
	job, _, _ := p.cachedForegroundScan()
	return job
}

// cachedForegroundScan numbers the scan while the cache lock fixes the read
// order, so a later number always carries a reading taken no earlier. The
// leader cwd is read under the same lock for the same reason.
func (p *Pane) cachedForegroundScan() (platform.ForegroundJob, string, uint64) {
	c := &p.processCache
	c.mu.Lock()
	defer c.mu.Unlock()
	key := foregroundCacheKey{
		shellPID: p.ShellPID(),
		groupID:  platform.ForegroundPID(p.ptyFD),
	}
	// Cheap identity/cwd probes stay current even while the group scan is cached.
	key.shellCwd = platform.ProcCwd(key.shellPID)
	key.leaderCwd = platform.ProcCwd(key.groupID)
	key.leaderName = platform.ProcName(key.groupID)
	now := time.Now()
	if key != c.key || now.Sub(c.readAt) >= foregroundJobCacheLifetime {
		c.job = platform.ForegroundJobOf(p.ptyFD)
		c.key, c.readAt = key, now
		job := c.job
		c.observed.Store(&job)
	}
	cwd := key.leaderCwd
	if c.job.ProcessGroupID != key.groupID {
		cwd = platform.ProcCwd(c.job.ProcessGroupID)
	}
	return c.job, cwd, p.processPollSeq.Add(1)
}
