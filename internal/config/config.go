// Package config loads the per-Channel YAML file.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"regexp"
	"time"

	"gopkg.in/yaml.v3"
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

type Config struct {
	Channel string `yaml:"channel"`
	// Archive is the root the Library paths are relative to.
	Archive string `yaml:"archive"`
	Library string `yaml:"library"` // Library database written by ingest
	State   string `yaml:"state"`   // this Channel's state database
	WorkDir string `yaml:"workdir"` // FIFOs and the overlay file
	// Output is an MPEG-TS file or an srt:// URL. One Output for now; Output Profiles come later.
	Output          string        `yaml:"output"`
	Encode          Encode        `yaml:"encode"`
	Playlist        []string      `yaml:"playlist"` // Library paths, relative to Archive
	CheckpointEvery time.Duration `yaml:"checkpoint_every"`
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Load reads path, replaces ${NAME} with environment variables (so secrets stay out of the
// file) and rejects unknown keys.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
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
		return Config{}, fmt.Errorf("%s: environment variables not set: %v", path, missing)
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
		"state": c.State, "workdir": c.WorkDir, "output": c.Output,
	} {
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
		}
	}
	return errors.Join(errs...)
}
