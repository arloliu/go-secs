package hsmsproxy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"time"

	"github.com/arloliu/fuda"
	"gopkg.in/yaml.v3"
)

// Config holds the settings of a [Proxy].
//
// Start from [DefaultConfig] or [LoadFile]: the zero value is not valid.
// AllowedTargets is the only setting without a default.
type Config struct {
	// Listen is the address the service listens on.
	// The package itself does not use it, because the caller of [Proxy.Serve] opens the listener.
	Listen string `yaml:"listen" default:":7000"`

	// AllowedTargets are the networks the proxy may connect to, such as "10.0.0.0/8".
	// At least one is required.
	AllowedTargets []string `yaml:"allowedTargets" validate:"required,min=1"`

	// RequestTimeout is how long a client may take to send its CONNECT, and to take the answer.
	RequestTimeout time.Duration `yaml:"requestTimeout" default:"5s" validate:"gt=0"`

	// CloseTimeout is go-secs' limit for closing the connection of a leg.
	CloseTimeout time.Duration `yaml:"closeTimeout" default:"10s" validate:"gt=0"`

	// Client holds the settings of the connections to the clients.
	Client ClientConfig `yaml:"client"`

	// Equipment holds the settings of the connections to the equipments.
	Equipment EquipmentConfig `yaml:"equipment"`

	// MaxClientAway is how long an equipment's connection is kept without a client.
	// A client can send another value for its target.
	MaxClientAway time.Duration `yaml:"maxClientAway" default:"40s" validate:"gt=0"`

	// ResendUnanswered makes the proxy send a message that a client received and did not answer to the next client.
	// A client can send another value for its target.
	ResendUnanswered bool `yaml:"resendUnanswered" default:"true"`

	// QueueSize limits the memory for the messages queued for one target, both directions together.
	// A message counts as its body plus 400 bytes, which is about what it takes besides.
	// The limit must have room for the largest message, whose body is
	// [github.com/arloliu/go-secs/v2/hsms.MaxMessageSize] less the 10 bytes of the header.
	QueueSize fuda.ByteSize `yaml:"queueSize" default:"32MiB" validate:"gte=16777605"`

	// FrameBufferLimit is the largest buffer that a connection keeps for copies of the messages it sends;
	// 0 keeps none.
	// A larger message costs a buffer of its own each time, but holds no memory afterwards.
	// See [github.com/arloliu/go-secs/v2/hsms.WithWireObserverBufferLimit].
	FrameBufferLimit fuda.ByteSize `yaml:"frameBufferLimit" default:"512KiB" validate:"gte=0"`

	// Peers holds the settings for several proxies that share the clients.
	Peers PeersConfig `yaml:"peers"`

	// Memory holds the settings of the memory guard.
	Memory MemoryConfig `yaml:"memory"`
}

// ClientConfig holds the settings of the connections to the clients.
type ClientConfig struct {
	// T6 is the control transaction timeout.
	T6 time.Duration `yaml:"t6" default:"5s" validate:"gt=0"`
	// T7 is how long a client may take to send its Select.req after the proxy accepted it.
	T7 time.Duration `yaml:"t7" default:"10s" validate:"gt=0"`
	// T8 is the network intercharacter timeout.
	T8 time.Duration `yaml:"t8" default:"5s" validate:"gt=0"`
	// WriteTimeout is how long one message to a client that does not read may take.
	WriteTimeout time.Duration `yaml:"writeTimeout" default:"10s" validate:"gt=0"`
	// Linktest holds the settings of the proxy's linktests to the client.
	Linktest ClientLinktestConfig `yaml:"linktest"`
}

// ClientLinktestConfig holds the settings of the proxy's linktests to a client.
type ClientLinktestConfig struct {
	// Interval is the time between two linktests.
	Interval time.Duration `yaml:"interval" default:"5s" validate:"gt=0"`
	// FailThreshold is the number of failed linktests in a row that ends the connection.
	FailThreshold int `yaml:"failThreshold" default:"1" validate:"gte=1"`
	// Suppression skips a linktest while messages move in either direction.
	// It is off by default, because messages to a client that is gone would then hide that it is gone.
	Suppression bool `yaml:"suppression" default:"false"`
}

// EquipmentConfig holds the settings of the connections to the equipments.
type EquipmentConfig struct {
	// ConnectTimeout limits one TCP connect, the lookup of the name included.
	ConnectTimeout time.Duration `yaml:"connectTimeout" default:"3s" validate:"gt=0"`
	// T6 is the control transaction timeout, so also how long the equipment may take to accept the Select.
	// A client can send another value for its target.
	T6 time.Duration `yaml:"t6" default:"5s" validate:"gt=0"`
	// T8 is the network intercharacter timeout.
	// A client can send another value for its target.
	T8 time.Duration `yaml:"t8" default:"5s" validate:"gt=0"`
	// WriteTimeout is how long one message to an equipment that does not read may take.
	WriteTimeout time.Duration `yaml:"writeTimeout" default:"30s" validate:"gt=0"`
	// Linktest holds the settings of the proxy's linktests to the equipment.
	Linktest EquipmentLinktestConfig `yaml:"linktest"`
}

// EquipmentLinktestConfig holds the settings of the proxy's linktests to an equipment.
type EquipmentLinktestConfig struct {
	// Interval is the time between two linktests; 0 turns them off.
	// A client can send another value for its target.
	Interval time.Duration `yaml:"interval" default:"60s" validate:"gte=0"`
	// FailThreshold is the number of failed linktests in a row that ends the connection.
	// A client can send another value for its target.
	FailThreshold int `yaml:"failThreshold" default:"3" validate:"gte=1"`
	// Suppression skips a linktest while messages move in either direction.
	Suppression bool `yaml:"suppression" default:"true"`
}

// PeersConfig holds the settings for several proxies behind one address, such as a Service of Kubernetes.
//
// A proxy that gets a client whose equipment it does not have asks the others,
// and redirects the client to the one that has it.
// All of them need the same settings here.
type PeersConfig struct {
	// Address is a host and a port that lead to every proxy, this one included; the host is looked up for each such client.
	// Empty means that this proxy is alone.
	Address string `yaml:"address"`
	// Timeout limits the lookup and the answers together.
	// A proxy that has not answered by then counts as one that does not have the equipment.
	// The connect timeout of every client has to be longer.
	Timeout time.Duration `yaml:"timeout" default:"500ms" validate:"gt=0"`
}

// MemoryConfig holds the settings of the memory guard.
//
// The guard compares the memory in use with the limit of the container or the machine.
// When memory is short and a collection does not help, the proxy ends the equipment connection with the longest queue.
type MemoryConfig struct {
	// Guard turns the memory guard on.
	// It watches the whole process, so a program that embeds the proxy usually turns it off.
	Guard bool `yaml:"guard" default:"true"`
	// CheckInterval is the time between two checks.
	CheckInterval time.Duration `yaml:"checkInterval" default:"100ms" validate:"gt=0"`
	// SafetyMargin is the part of the limit that is kept free.
	SafetyMargin float64 `yaml:"safetyMargin" default:"0.2" validate:"gte=0,lt=1"`
	// MinQueueSize is the queue below which a connection never ends for lack of memory.
	MinQueueSize fuda.ByteSize `yaml:"minQueueSize" default:"1MiB" validate:"gte=0"`
}

// DefaultConfig returns the default settings, without AllowedTargets.
func DefaultConfig() Config {
	var cfg Config
	fuda.MustSetDefaults(&cfg) // the defaults are constants in the tags above, so this cannot depend on anything else

	return cfg
}

// LoadFile reads the settings from the YAML file at path.
//
// A setting that is not in the file has its default.
// An explicit 0 or false stays what it is; a duration of 0 is written with its unit, as in "0s".
//
// Returns:
//   - Config: the settings
//   - error: a file that cannot be read, a key that is not a setting, or a value that is not valid
func LoadFile(path string) (Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the caller names the file
	if err != nil {
		return Config{}, fmt.Errorf("hsmsproxy: %w", err)
	}

	// fuda ignores unknown keys, and an ignored one would leave the operator with a value nobody asked for.
	strict := yaml.NewDecoder(bytes.NewReader(data))
	strict.KnownFields(true)

	if err := strict.Decode(new(Config)); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("hsmsproxy: %s: %w", path, err)
	}

	// Neither pass would look at a second document.
	if err := strict.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("hsmsproxy: %s: the settings have to be one YAML document", path)
	}

	var cfg Config
	if err := fuda.LoadBytes(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("hsmsproxy: %s: %w", path, err)
	}

	if _, err := cfg.check(); err != nil {
		return Config{}, fmt.Errorf("hsmsproxy: %s: %w", path, err)
	}

	return cfg, nil
}

// check validates the settings and returns the networks of AllowedTargets.
// It changes nothing, so a false or a 0 that the caller set stays.
func (c *Config) check() ([]netip.Prefix, error) {
	if err := fuda.Validate(c); err != nil {
		return nil, fmt.Errorf("invalid settings: %w", err)
	}

	if c.Peers.Address != "" {
		if _, err := parseTarget(c.Peers.Address); err != nil {
			return nil, fmt.Errorf("peers.address: %q is not a host and a port from 1 to 65535", c.Peers.Address)
		}
	}

	return c.networks()
}

// networks parses AllowedTargets.
func (c *Config) networks() ([]netip.Prefix, error) {
	networks := make([]netip.Prefix, 0, len(c.AllowedTargets))

	for _, s := range c.AllowedTargets {
		network, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("allowedTargets: %q is not a network such as 10.0.0.0/8", s)
		}

		// The proxy compares the IPv4 form of such an address, so this entry would never match.
		if network.Addr().Is4In6() {
			return nil, fmt.Errorf("allowedTargets: write %q as an IPv4 network", s)
		}

		networks = append(networks, network)
	}

	return networks, nil
}
