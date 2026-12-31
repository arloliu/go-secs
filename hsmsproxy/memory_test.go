package hsmsproxy

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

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
			h.read(equipment.addr, func(l *link) { n = l.equipment.bytes })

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
