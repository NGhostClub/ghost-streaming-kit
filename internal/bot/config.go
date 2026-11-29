package bot

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/NGhostClub/ghost-streaming-kit/internal/config"
)

// FileConfig is the bot's config file.
type FileConfig struct {
	API struct {
		// URL is the runner's `api.listen` address; it must be on this machine, because the token
		// travels in clear text.
		URL   string `yaml:"url"`
		Token string `yaml:"token"` // from `ctl token create <name> moderator`
	} `yaml:"api"`
	GoodGame struct {
		// Channel is the channel name (goodgame.ru/<name>) or its numeric id.
		Channel string `yaml:"channel"`
		// UserID and Token are the bot's own GoodGame account; leave them out to only read the chat.
		UserID int    `yaml:"user_id"`
		Token  string `yaml:"token"`
	} `yaml:"goodgame"`
	Prefix   string        `yaml:"prefix"`
	Cooldown time.Duration `yaml:"cooldown"`
}

// LoadFile reads the config, expanding ${NAME} from the environment.
func LoadFile(path string) (FileConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return FileConfig{}, err
	}
	if raw, err = config.ExpandEnv(raw); err != nil {
		return FileConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	var c FileConfig
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return FileConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return FileConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func (c FileConfig) validate() error {
	var errs []error
	u, err := url.Parse(c.API.URL)
	host := ""
	if err == nil {
		host = u.Hostname()
	}
	if err != nil || u.Scheme != "http" || (host != "localhost" && !net.ParseIP(host).IsLoopback()) {
		errs = append(errs, fmt.Errorf("api.url %q must be http://127.0.0.1:<port> (the runner's api.listen)", c.API.URL))
	}
	if c.API.Token == "" {
		errs = append(errs, errors.New("api.token is required"))
	}
	if c.GoodGame.Channel == "" {
		errs = append(errs, errors.New("goodgame.channel is required"))
	}
	if (c.GoodGame.UserID == 0) != (c.GoodGame.Token == "") {
		errs = append(errs, errors.New("goodgame.user_id and goodgame.token go together (leave both out to only read)"))
	}
	return errors.Join(errs...)
}
