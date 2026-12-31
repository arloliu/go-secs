package hsmsproxy

import (
	"context"
	"time"

	"github.com/arloliu/oomori"
)

// memoryGuard is the part of [oomori.Guard] that the proxy uses.
type memoryGuard interface {
	Level() oomori.Level
	Reclaim(ctx context.Context) (oomori.Reclaimed, error)
	Close() error
}

var _ memoryGuard = (*oomori.Guard)(nil)

// watch asks guard every CheckInterval whether memory is short, until the proxy stops.
func (p *Proxy) watch(guard memoryGuard) {
	p.guard = guard

	p.work.Go(func() {
		ticker := time.NewTicker(p.cfg.Memory.CheckInterval)
		defer ticker.Stop()

		for {
			select {
			case <-p.ctx.Done():
				return
			case <-ticker.C:
				if exhausted(p.ctx, guard) {
					p.shed()
				}
			}
		}
	})
}

// exhausted reports whether memory is short and a collection did not help.
//
// A guard that puts the collection off, because the last one was a moment ago, or that fails, has not shown that.
// The next check asks again.
func exhausted(ctx context.Context, guard memoryGuard) bool {
	if guard.Level() != oomori.LevelCritical {
		return false
	}

	reclaimed, err := guard.Reclaim(ctx)

	return err == nil && reclaimed.Collected && reclaimed.Available <= 0
}

// shed ends the equipment leg with the most queued bytes.
// It measures one queue after the other, so the one it ends may have become shorter than another meanwhile.
// It leaves alone those below MinQueueSize, because that would free nothing worth a disconnect.
func (p *Proxy) shed() {
	var (
		longest *leg
		most    int64
	)

	least := max(p.cfg.Memory.MinQueueSize.Int64(), 1)

	p.mu.Lock()
	for _, l := range p.links {
		l.mu.Lock()
		if e := l.equipment; e != nil && !e.ended && e.bytes >= least && e.bytes > most {
			longest, most = e, e.bytes
		}
		l.mu.Unlock()
	}
	p.mu.Unlock()

	if longest == nil {
		return
	}

	p.at(atShed, nil, nil)

	l := longest.link

	l.mu.Lock()
	defer l.mu.Unlock()

	if longest.bytes >= least { // the client may have emptied it since
		l.end(longest, endedByMemory)
	}
}
