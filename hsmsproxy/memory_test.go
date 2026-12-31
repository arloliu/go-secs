package hsmsproxy

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/arloliu/go-secs/hsmsproxy/internal/testpeer"
	"github.com/arloliu/oomori"
	"github.com/stretchr/testify/require"
)

// fakeGuard is a memory guard whose answers the test sets.
type fakeGuard struct {
	mu        sync.Mutex
	level     oomori.Level
	reclaimed oomori.Reclaimed
	err       error
	levels    int  // calls of Level
	reclaims  int  // calls of Reclaim
	once      bool // only the next collection runs
	closed    bool
}

func (g *fakeGuard) Level() oomori.Level {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.levels++

	return g.level
}

func (g *fakeGuard) Reclaim(context.Context) (oomori.Reclaimed, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.reclaims++

	if g.once && g.reclaims > 1 {
		return oomori.Reclaimed{}, nil
	}

	return g.reclaimed, g.err
}

func (g *fakeGuard) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.closed = true

	return nil
}

// Short memory ends the longest queue first, one at a time, and only after a collection that left no room.
func TestMemory(t *testing.T) {
	t.Parallel()

	const minQueueSize = 1000

	h := newHarness(t, func(cfg *Config) {
		cfg.Memory.CheckInterval = 5 * time.Millisecond
		cfg.Memory.MinQueueSize = minQueueSize
	})

	guard := &fakeGuard{level: oomori.LevelNormal}
	set := func(level oomori.Level, reclaimed oomori.Reclaimed, err error) {
		guard.mu.Lock()
		defer guard.mu.Unlock()

		guard.level, guard.reclaimed, guard.err = level, reclaimed, err
		guard.levels, guard.reclaims = 0, 0
	}
	checked := func(n int) {
		h.eventually("checks of the memory", func() bool {
			guard.mu.Lock()
			defer guard.mu.Unlock()

			return guard.levels >= n
		})
	}

	// Six equipments whose events wait for a client.
	targets := make([]string, 0, 6)
	for _, size := range []int{2, 5, 1, 4, 3, 0} {
		size = size*minQueueSize + minQueueSize/2
		equipment := newScripted(t, nil)
		client, peer := h.pair(equipment)
		h.disconnect(equipment.addr, client)
		require.NoError(t, peer.Send(event(1, make([]byte, size)...)))
		h.eventually("event queued", func() bool {
			n := 0
			h.read(equipment.addr, func(l *link) { n = int(l.equipment.bytes) })

			return n > size
		})
		targets = append(targets, equipment.addr)
	}

	h.watch(guard)

	noRoom := oomori.Reclaimed{Collected: true, Available: 0}
	for _, tt := range []struct {
		name      string
		level     oomori.Level
		reclaimed oomori.Reclaimed
		err       error
	}{
		{"enough memory", oomori.LevelNormal, noRoom, nil},
		{"memory is low", oomori.LevelLow, noRoom, nil},
		{"the collection gave room", oomori.LevelCritical, oomori.Reclaimed{Collected: true, Available: 1}, nil},
		{"no collection ran", oomori.LevelCritical, oomori.Reclaimed{Available: -1}, nil},
		{"the guard fails", oomori.LevelCritical, noRoom, errors.New("no reading")},
	} {
		set(tt.level, tt.reclaimed, tt.err)
		checked(5)
		require.Empty(t, h.log.Lines("leg ended", "leg", "equipment"), tt.name)

		guard.mu.Lock()
		require.Equal(t, tt.level == oomori.LevelCritical, guard.reclaims > 0, tt.name)
		guard.mu.Unlock()
	}

	guard.mu.Lock()
	guard.once = true
	guard.mu.Unlock()

	// The longest queue first, and one for each collection.
	for i, target := range []string{targets[1], targets[3], targets[4], targets[0], targets[2]} {
		set(oomori.LevelCritical, oomori.Reclaimed{Collected: true, Available: -1}, nil)
		h.log.Await(t, 1, "leg ended", "leg", "equipment", "cause", "memory is short", "level", "ERROR", "target", target)
		checked(5)
		require.Len(t, h.log.Lines("leg ended", "leg", "equipment"), i+1)
	}

	set(oomori.LevelCritical, noRoom, nil)
	checked(5)
	require.Len(t, h.log.Lines("leg ended", "leg", "equipment"), 5, "a short queue has to stay")

	require.NoError(t, h.Close())
	require.True(t, guard.closed)
}

// The queue that was chosen can become shorter before its leg is ended.
// The leg stays only if the queue is then too short to matter.
func TestMemory_QueueShrinksMeanwhile(t *testing.T) {
	t.Parallel()

	for left, ended := range []int{0, 1} {
		t.Run(fmt.Sprintf("%d left", left), func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, func(cfg *Config) {
				cfg.Memory.CheckInterval = 5 * time.Millisecond
				cfg.Memory.MinQueueSize = 1000
			})
			equipment := newScripted(t, nil)
			client, peer := h.pair(equipment)
			require.NoError(t, peer.Send(event(1, make([]byte, 1000)...), event(2, make([]byte, 1000)...)))
			messages := []testpeer.Frame{client.Next(t, testpeer.Data), client.Next(t, testpeer.Data)}

			held := h.hold(atShed, false)
			guard := &fakeGuard{level: oomori.LevelCritical, reclaimed: oomori.Reclaimed{Collected: true}}
			h.watch(guard)
			held.wait()
			guard.mu.Lock()
			guard.level = oomori.LevelNormal // so the held check alone decides
			checks := guard.levels
			guard.mu.Unlock()

			for _, m := range messages[left:] {
				require.NoError(t, client.Send(m.Reply()))
				receive(t, equipment.data, "reply")
			}
			h.eventually("queue shorter", func() bool {
				n := 0
				h.read(equipment.addr, func(l *link) { n = l.equipment.len() })

				return n == left
			})
			held.open()
			h.eventually("another check", func() bool {
				guard.mu.Lock()
				defer guard.mu.Unlock()

				return guard.levels > checks
			})
			require.Len(t, h.log.Lines("leg ended", "leg", "equipment", "cause", endedByMemory), ended)
		})
	}
}

// Sizes above 2 GiB count where an int has 32 bits too.
func TestMemory_LargeSizes(t *testing.T) {
	t.Parallel()

	h := newHarness(t, func(cfg *Config) {
		cfg.QueueSize = 3 << 30
		cfg.Memory.MinQueueSize = 2 << 30
	})
	equipment := newScripted(t, nil)
	client, peer := h.pair(equipment)
	require.NoError(t, peer.Send(event(1)))
	client.Next(t, testpeer.Data)
	h.shed()
	require.Empty(t, h.log.Lines("leg ended"))

	h.read(equipment.addr, func(l *link) {
		l.equipment.bytes += 3<<30 - 2*messageOverhead // as if that much were queued
		l.limit(l.equipment)
		require.False(t, l.equipment.ended)
		l.equipment.bytes += 2 * messageOverhead
		l.limit(l.equipment)
		require.True(t, l.equipment.ended)
	})
}

// A connection keeps a buffer of the largest message it sent, up to the limit and no longer than it lives.
func TestFrameBufferLimit(t *testing.T) { // not parallel, because it measures the heap
	const size = 8 << 20

	// kept returns what the proxy holds after it has passed on one large message.
	kept := func(change func(*Config)) int64 {
		h := newHarness(t, change)
		equipment := newScripted(t, nil)
		client, peer := h.pair(equipment)
		before := liveHeap()

		require.NoError(t, peer.Send(event(1, make([]byte, size)...)))
		require.Len(t, client.Next(t, testpeer.Data), 10+size)
		require.NoError(t, client.Send(event(1).Reply()))
		receive(t, equipment.data, "reply")

		held := liveHeap() - before
		t.Logf("%d bytes held", held)

		return held
	}

	require.Less(t, kept(func(*Config) {}), int64(size/2), "the default keeps none of this size")
	require.Greater(t, kept(func(cfg *Config) { cfg.FrameBufferLimit = 3 << 30 }), int64(size/2), "a higher limit keeps it")
}

// The variable is oomori's own, so a wrong value in it has to stop the start as a wrong setting does.
func TestMemory_InvalidLimit(t *testing.T) {
	t.Setenv("OOMORI_MEMORY_LIMIT", "a lot")

	cfg := testConfig()
	cfg.Memory.Guard = true
	_, err := New(cfg, nil)
	require.ErrorIs(t, err, oomori.ErrInvalidConfig)

	// Without the guard nobody reads it.
	cfg.Memory.Guard = false
	p, err := New(cfg, nil)
	require.NoError(t, err)
	require.NoError(t, p.Close())
}

// The same with the real guard, which is told a limit that leaves no room.
func TestMemory_RealGuard(t *testing.T) {
	t.Setenv("OOMORI_MEMORY_LIMIT", "1")

	h := newHarness(t, func(cfg *Config) {
		cfg.Memory.Guard = true
		cfg.Memory.MinQueueSize = 1000
	})
	equipment := newScripted(t, nil)
	client, peer := h.pair(equipment)
	h.disconnect(equipment.addr, client)
	require.NoError(t, peer.Send(event(1, make([]byte, 1000)...)))
	h.log.Await(t, 1, "leg ended", "leg", "equipment", "cause", "memory is short")
}
