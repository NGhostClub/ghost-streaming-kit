// Package config loads the per-Channel YAML file.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

type Encode struct {
	Width      int    `yaml:"width"`
	Height     int    `yaml:"height"`
	FPS        int    `yaml:"fps"`
	VideoKbps  int    `yaml:"video_kbps"`
	Preset     string `yaml:"preset"`
	AudioKbps  int    `yaml:"audio_kbps"`
	SampleRate int    `yaml:"sample_rate"`
}

// Output is one place the stream is sent to. Without its own encode it shares the canonical
// one; with one it gets its own rendition (one more NVENC session).
type Output struct {
	Name   string  `yaml:"name"`
	URL    string  `yaml:"url"`
	Format string  `yaml:"format"` // flv or mpegts; by default rtmp(s) is flv and everything else mpegts
	Encode *Encode `yaml:"encode"` // fields left out keep the canonical value
}

type API struct {
	// Socket is the unix socket of the local admin API; default: control.sock in WorkDir.
	Socket string `yaml:"socket"`
	// Listen is an optional 127.0.0.1 address for clients that use bearer tokens (bots).
	Listen string `yaml:"listen"`
	// Permissions replaces the Roles allowed for a Command, e.g. skip: [admin, moderator].
	Permissions map[string][]string `yaml:"permissions"`
}

type Config struct {
	Channel string `yaml:"channel"`
	// Archive is the root the Library paths are relative to.
	Archive string `yaml:"archive"`
	Library string `yaml:"library"` // Library database written by ingest
	State   string `yaml:"state"`   // this Channel's state database
	WorkDir string `yaml:"workdir"` // FIFOs and the overlay file

	// AudioLanguage is the language (as tagged, e.g. "rus") of the audio track to play; the first
	// track when empty or when an Item has none in that language.
	AudioLanguage string `yaml:"audio_language"`
	// Slate is an image (absolute path) shown when there is nothing to play; empty means black.
	Slate string `yaml:"slate"`
	// Output is the shorthand for a single Output named "main"; use Outputs for several.
	Output          string        `yaml:"output"`
	Outputs         []Output      `yaml:"outputs"`
	Encode          Encode        `yaml:"encode"`
	Playlist        []string      `yaml:"playlist"` // Library paths, relative to Archive
	CheckpointEvery time.Duration `yaml:"checkpoint_every"`
	API             API           `yaml:"api"`
	// Voting holds the starting settings; once changed through the API, the Channel's state
	// database keeps the current ones.
	Voting voting.Settings `yaml:"voting"`
}

var outputName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// AllOutputs is the list of Outputs, the single `output` shorthand included.
func (c Config) AllOutputs() []Output {
	if len(c.Outputs) > 0 {
		return c.Outputs
	}
	return []Output{{Name: "main", URL: c.Output}}
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ExpandEnv replaces ${NAME} with environment variables, so secrets stay out of config files; it
// fails naming every variable that is not set.
func ExpandEnv(raw []byte) ([]byte, error) {
	var missing []string
	raw = envRef.ReplaceAllFunc(raw, func(m []byte) []byte {
		name := string(envRef.FindSubmatch(m)[1])
		v, ok := os.LookupEnv(name)
		if !ok {
			missing = append(missing, name)
		}
		return []byte(v)
	})
	if len(missing) > 0 {
		return nil, fmt.Errorf("environment variables not set: %v", missing)
	}
	return raw, nil
}

// Load reads path, expands ${NAME} from the environment and rejects unknown keys.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	if raw, err = ExpandEnv(raw); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}

	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func (c Config) validate() error {
	var errs []error
	for name, v := range map[string]string{
		"channel": c.Channel, "archive": c.Archive, "library": c.Library,
		"state": c.State, "workdir": c.WorkDir,
	} {
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
		}
	}
	switch {
	case c.Output != "" && len(c.Outputs) > 0:
		errs = append(errs, errors.New("use either output or outputs, not both"))
	case c.Output == "" && len(c.Outputs) == 0:
		errs = append(errs, errors.New("output (or outputs) is required"))
	}
	seen := map[string]bool{}
	for i, o := range c.Outputs {
		switch {
		case !outputName.MatchString(o.Name):
			errs = append(errs, fmt.Errorf("outputs[%d]: name %q must be letters, digits, '_' or '-'", i, o.Name))
		case seen[o.Name]:
			errs = append(errs, fmt.Errorf("outputs[%d]: name %q is used twice", i, o.Name))
		case o.URL == "":
			errs = append(errs, fmt.Errorf("output %q: url is required", o.Name))
		case o.Format != "" && o.Format != "flv" && o.Format != "mpegts":
			errs = append(errs, fmt.Errorf("output %q: format must be flv or mpegts", o.Name))
		}
		seen[o.Name] = true
	}
	if err := c.Voting.WithDefaults().Validate(); err != nil {
		errs = append(errs, fmt.Errorf("voting: %w", err))
	}
	if c.API.Listen != "" {
		host, _, err := net.SplitHostPort(c.API.Listen)
		if ip := net.ParseIP(host); err != nil || (host != "localhost" && (ip == nil || !ip.IsLoopback())) {
			errs = append(errs, fmt.Errorf("api.listen %q must be a loopback address such as 127.0.0.1:8080", c.API.Listen))
		}
	}
	return errors.Join(errs...)
}

// SocketPath is where the local admin API listens.
func (c Config) SocketPath() string {
	if c.API.Socket != "" {
		return c.API.Socket
	}
	return filepath.Join(c.WorkDir, "control.sock")
}
