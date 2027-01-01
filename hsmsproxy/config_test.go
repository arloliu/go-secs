package hsmsproxy

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arloliu/go-secs/hsmsproxy/internal/testpeer"
	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestDefaultConfig(t *testing.T) {
	t.Parallel()

	want := Config{
		Listen:         ":7000",
		RequestTimeout: 5 * time.Second,
		CloseTimeout:   10 * time.Second,
		Client: ClientConfig{
			T6: 5 * time.Second, T7: 10 * time.Second, T8: 5 * time.Second, WriteTimeout: 10 * time.Second,
			Linktest: ClientLinktestConfig{Interval: 5 * time.Second, FailThreshold: 1, Suppression: false},
		},
		Equipment: EquipmentConfig{
			ConnectTimeout: 3 * time.Second, T6: 5 * time.Second, T8: 5 * time.Second, WriteTimeout: 30 * time.Second,
			Linktest: EquipmentLinktestConfig{Interval: 60 * time.Second, FailThreshold: 3, Suppression: true},
		},
		MaxClientAway:    40 * time.Second,
		ResendUnanswered: true,
		QueueSize:        32 << 20,
		FrameBufferLimit: 512 << 10,
		Peers:            PeersConfig{Timeout: 500 * time.Millisecond},
		Memory:           MemoryConfig{Guard: true, CheckInterval: 100 * time.Millisecond, SafetyMargin: 0.2, MinQueueSize: 1 << 20},
	}
	require.Equal(t, want, DefaultConfig())

	want.AllowedTargets = []string{"10.0.0.0/8"}
	got, err := LoadFile(testpeer.ConfigFile(t, "allowedTargets: [10.0.0.0/8]\n"))
	require.NoError(t, err)
	require.Equal(t, want, got, "the file has the same defaults")

	// The largest message has to fit; the limit in the tag cannot name the constant.
	require.EqualValues(t, 16777605, hsms.MaxMessageSize-10+messageOverhead)
}

// The README shows a file with every setting and its default.
func TestLoadFile_README(t *testing.T) {
	t.Parallel()

	readme, err := os.ReadFile("README.md")
	require.NoError(t, err)

	for block := range strings.SplitSeq(string(readme), "```yaml\n") {
		block, _, _ = strings.Cut(block, "```")
		if !strings.HasPrefix(block, "listen:") {
			continue
		}

		got, err := LoadFile(testpeer.ConfigFile(t, block))
		require.NoError(t, err)

		want := DefaultConfig()
		want.AllowedTargets = []string{"10.0.0.0/8"}
		require.Equal(t, want, got)

		var file, all map[string]any
		require.NoError(t, yaml.Unmarshal([]byte(block), &file))
		data, err := yaml.Marshal(want)
		require.NoError(t, err)
		require.NoError(t, yaml.Unmarshal(data, &all))
		require.ElementsMatch(t, keys("", all), keys("", file), "every setting is shown")

		return
	}

	require.Fail(t, "the README shows no file")
}

// The README shows objects for Kubernetes, one of which holds the file.
func TestLoadFile_READMEKubernetes(t *testing.T) {
	t.Parallel()

	readme, err := os.ReadFile("README.md")
	require.NoError(t, err)

	_, objects, ok := strings.Cut(string(readme), "```yaml\napiVersion:")
	require.True(t, ok)
	objects, _, _ = strings.Cut("apiVersion:"+objects, "```")

	var kinds []string

	for decoder := yaml.NewDecoder(strings.NewReader(objects)); ; {
		var object struct {
			Kind string            `yaml:"kind"`
			Data map[string]string `yaml:"data"`
		}

		if err := decoder.Decode(&object); errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)

		if kinds = append(kinds, object.Kind); object.Kind != "ConfigMap" {
			continue
		}

		cfg, err := LoadFile(testpeer.ConfigFile(t, object.Data["proxy.yaml"]))
		require.NoError(t, err)
		require.Equal(t, "hsmsproxy-peers:7000", cfg.Peers.Address)
		require.Equal(t, 2*time.Minute, cfg.MaxClientAway)
	}

	require.Equal(t, []string{"ConfigMap", "Deployment", "Service", "Service", "PodDisruptionBudget"}, kinds)
}

// keys returns the names of all settings in a file, with the names of their groups.
func keys(prefix string, settings map[string]any) []string {
	var names []string

	for name, value := range settings {
		if group, ok := value.(map[string]any); ok {
			names = append(names, keys(prefix+name+".", group)...)
		} else {
			names = append(names, prefix+name)
		}
	}

	return names
}

func TestLoadFile(t *testing.T) {
	t.Parallel()

	got, err := LoadFile(testpeer.ConfigFile(t, `
listen: "127.0.0.1:7001"
allowedTargets: ["10.0.0.0/8", "2001:db8::/32"]
requestTimeout: 1s
closeTimeout: 2s
client:
  t6: 3s
  t7: 4s
  t8: 6s
  writeTimeout: 7s
  linktest: {interval: 8s, failThreshold: 9, suppression: true}
equipment:
  connectTimeout: 11s
  t6: 12s
  t8: 13s
  writeTimeout: 14s
  linktest: {interval: 0s, failThreshold: 15, suppression: false}
maxClientAway: 1m30s
resendUnanswered: false
queueSize: 17MiB
frameBufferLimit: 0
peers: {address: "hsmsproxy-peers:7000", timeout: 200ms}
memory:
  guard: false
  checkInterval: 16ms
  safetyMargin: 0
  minQueueSize: 0
`))
	require.NoError(t, err)
	require.Equal(t, Config{
		Listen:         "127.0.0.1:7001",
		AllowedTargets: []string{"10.0.0.0/8", "2001:db8::/32"},
		RequestTimeout: time.Second,
		CloseTimeout:   2 * time.Second,
		Client: ClientConfig{
			T6: 3 * time.Second, T7: 4 * time.Second, T8: 6 * time.Second, WriteTimeout: 7 * time.Second,
			Linktest: ClientLinktestConfig{Interval: 8 * time.Second, FailThreshold: 9, Suppression: true},
		},
		Equipment: EquipmentConfig{
			ConnectTimeout: 11 * time.Second, T6: 12 * time.Second, T8: 13 * time.Second, WriteTimeout: 14 * time.Second,
			Linktest: EquipmentLinktestConfig{Interval: 0, FailThreshold: 15, Suppression: false},
		},
		MaxClientAway:    90 * time.Second,
		ResendUnanswered: false,
		QueueSize:        17 << 20,
		Peers:            PeersConfig{Address: "hsmsproxy-peers:7000", Timeout: 200 * time.Millisecond},
		Memory:           MemoryConfig{CheckInterval: 16 * time.Millisecond},
	}, got)
}

func TestLoadFile_Refused(t *testing.T) {
	t.Parallel()

	_, err := LoadFile(filepath.Join(t.TempDir(), "missing.yaml"))
	require.ErrorIs(t, err, os.ErrNotExist)

	const targets = "allowedTargets: [10.0.0.0/8]\n"

	for name, tt := range map[string]struct{ content, want string }{
		"empty file":            {"", "AllowedTargets"},
		"no targets":            {"listen: :7000\n", "AllowedTargets"},
		"empty targets":         {"allowedTargets: []\n", "AllowedTargets"},
		"target is no network":  {"allowedTargets: [10.0.0.1]\n", `"10.0.0.1" is not a network`},
		"unknown key":           {targets + "queuesize: 32MiB\n", "queuesize"},
		"unknown nested key":    {targets + "client: {t3: 5s}\n", "t3"},
		"key given twice":       {targets + "maxClientAway: 1s\nmaxClientAway: 2s\n", "maxClientAway"},
		"no unit":               {targets + "maxClientAway: 40\n", "Duration"},
		"duration of 0":         {targets + "maxClientAway: 0s\n", "MaxClientAway"},
		"negative duration":     {targets + "client: {t6: -1s}\n", "T6"},
		"client linktest off":   {targets + "client: {linktest: {interval: 0s}}\n", "Interval"},
		"negative interval":     {targets + "equipment: {linktest: {interval: -1s}}\n", "Interval"},
		"threshold of 0":        {targets + "equipment: {linktest: {failThreshold: 0}}\n", "FailThreshold"},
		"margin of 1":           {targets + "memory: {safetyMargin: 1}\n", "SafetyMargin"},
		"negative margin":       {targets + "memory: {safetyMargin: -0.1}\n", "SafetyMargin"},
		"queue below a message": {targets + "queueSize: 16MiB\n", "QueueSize"},
		"peers without a port":  {targets + "peers: {address: hsmsproxy-peers}\n", `peers.address: "hsmsproxy-peers" is not a host and a port`},
		"peers without a host":  {targets + "peers: {address: ':7000'}\n", "peers.address"},
		"peers with port 0":     {targets + "peers: {address: 'hsmsproxy-peers:0'}\n", "peers.address"},
		"peers with no time":    {targets + "peers: {timeout: 0s}\n", "Timeout"},
		"not YAML":              {"allowedTargets: [\n", "yaml"},
		"second document":       {targets + "---\nmaxClientAway: 1s\n", "one YAML document"},
		"unknown key in it":     {targets + "---\nunknown: 1s\n", "one YAML document"},
		"second one not YAML":   {targets + "---\n[\n", "one YAML document"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := LoadFile(testpeer.ConfigFile(t, tt.content))
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// New checks what a program has set, and fills in nothing.
func TestNew_Config(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*Config){
		"no targets":            func(c *Config) { c.AllowedTargets = nil },
		"target is no network":  func(c *Config) { c.AllowedTargets = []string{"10.0.0.1"} },
		"duration of 0":         func(c *Config) { c.Client.T7 = 0 },
		"negative duration":     func(c *Config) { c.Equipment.T8 = -1 },
		"client linktest off":   func(c *Config) { c.Client.Linktest.Interval = 0 },
		"threshold of 0":        func(c *Config) { c.Client.Linktest.FailThreshold = 0 },
		"margin of 1":           func(c *Config) { c.Memory.SafetyMargin = 1 },
		"queue below a message": func(c *Config) { c.QueueSize = 16 << 20 },
		"negative limit":        func(c *Config) { c.FrameBufferLimit = -1 },
		"peers without a port":  func(c *Config) { c.Peers.Address = "hsmsproxy-peers" },
		"zero value":            func(c *Config) { *c = Config{} },
	} {
		cfg := testConfig()
		change(&cfg)
		_, err := New(cfg, nil)
		require.ErrorContains(t, err, "hsmsproxy: ", name)
	}

	cfg := testConfig()
	cfg.ResendUnanswered = false
	cfg.Equipment.Linktest = EquipmentLinktestConfig{Interval: 0, FailThreshold: 1, Suppression: false}
	cfg.Memory.SafetyMargin, cfg.Memory.MinQueueSize = 0, 0
	p, err := New(cfg, nil)
	require.NoError(t, err)
	require.Equal(t, cfg, p.cfg)
	require.NoError(t, p.Close())
}

// The settings of the legs that no other test sees at work.
func TestConfig_ReachesTheLegs(t *testing.T) {
	t.Parallel()

	const short = 200 * time.Millisecond

	t.Run("client T7", func(t *testing.T) {
		t.Parallel()

		equipment := newScripted(t, nil)
		h := newHarness(t, func(cfg *Config) { cfg.Client.T7 = short })
		h.connect(equipment.addr).Closed(t)
		h.log.Await(t, 1, "leg ended", "leg", "client", "cause", hsms.CauseT7Timeout.String()+": "+hsms.ErrT7Timeout.Error())
	})

	t.Run("client T8", func(t *testing.T) {
		t.Parallel()

		equipment := newScripted(t, nil)
		h := newHarness(t, func(cfg *Config) { cfg.Client.T8 = short })
		client, _ := h.pair(equipment)
		_, err := client.Write([]byte{0, 0, 0, 10, 1})
		require.NoError(t, err)
		client.Closed(t)
	})

	t.Run("client linktest threshold", func(t *testing.T) {
		t.Parallel()

		equipment := newScripted(t, nil)
		h := newHarness(t, func(cfg *Config) {
			cfg.Client.T6 = 50 * time.Millisecond
			cfg.Client.Linktest = ClientLinktestConfig{Interval: 50 * time.Millisecond, FailThreshold: 3}
		})
		client, _ := h.pair(equipment)
		probes := 0
		for _, f := range client.Closed(t) {
			if f.SType() == testpeer.LinktestReq {
				probes++
			}
		}
		require.Equal(t, 3, probes)
	})

	// Notices keep the line of one leg busy for ten intervals.
	busy := func(t *testing.T, suppression bool) (toClient, toEquipment int64) {
		t.Helper()

		var probes atomic.Int64

		equipment := newScripted(t, func(_ *testpeer.Raw, f testpeer.Frame) bool {
			if f.SType() == testpeer.LinktestReq {
				probes.Add(1)
			}

			return false
		})
		h := newHarness(t, func(cfg *Config) {
			cfg.Client.Linktest = ClientLinktestConfig{Interval: short, FailThreshold: 1, Suppression: suppression}
			cfg.Equipment.Linktest = EquipmentLinktestConfig{Interval: short, FailThreshold: 1, Suppression: suppression}
		})
		client, peer := h.pair(equipment)
		done := make(chan int64)

		go func() {
			n := int64(0)
			defer func() { done <- n }()

			for {
				f, err := client.Receive()
				if err != nil || f.SType() == testpeer.Data && f.ID() == 1 {
					return
				}

				if f.SType() == testpeer.LinktestReq {
					n++
					_ = client.Send(f.Response())
				}
			}
		}()

		for start := time.Now(); time.Since(start) < 10*short; {
			require.NoError(t, peer.Send(notice(0)))
			<-time.After(10 * time.Millisecond)
		}
		require.NoError(t, peer.Send(notice(1)))

		return <-done, probes.Load()
	}

	t.Run("linktest suppression on", func(t *testing.T) {
		t.Parallel()

		toClient, toEquipment := busy(t, true)
		require.LessOrEqual(t, toClient, int64(2)) // a slow machine can leave the line idle for an interval
		require.LessOrEqual(t, toEquipment, int64(2))
	})

	t.Run("linktest suppression off", func(t *testing.T) {
		t.Parallel()

		toClient, toEquipment := busy(t, false)
		require.Greater(t, toClient, int64(3))
		require.Greater(t, toEquipment, int64(3))
	})
}
