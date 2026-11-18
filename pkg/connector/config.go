package connector

import (
	_ "embed"
	"fmt"
	"strings"
	"text/template"
	"time"

	up "go.mau.fi/util/configupgrade"
	"gopkg.in/yaml.v3"

	"github.com/ascimov-hq/email/pkg/mailclient"
)

//go:embed example-config.yaml
var ExampleConfig string

const (
	minPollInterval = 30 * time.Second
	maxIdleFolders  = 5
)

type Config struct {
	DisplaynameTemplate string             `yaml:"displayname_template"`
	displaynameTemplate *template.Template `yaml:"-"`

	Sync     map[string]string `yaml:"sync"`
	Backfill struct {
		MaxInitialMessages int `yaml:"max_initial_messages"`
	} `yaml:"backfill"`
	MaxRoomRecipients int `yaml:"max_room_recipients"`

	modes map[mailclient.Role]mailclient.FolderMode `yaml:"-"`
}

type umConfig Config

func (c *Config) UnmarshalYAML(node *yaml.Node) error {
	if err := node.Decode((*umConfig)(c)); err != nil {
		return err
	}
	return c.PostProcess()
}

func ParseSyncModes(raw map[string]string) (map[mailclient.Role]mailclient.FolderMode, error) {
	modes := map[mailclient.Role]mailclient.FolderMode{}
	idle := 0
	for key, value := range raw {
		role := mailclient.Role(key)
		if !isSyncedRole(role) {
			return nil, fmt.Errorf("unknown sync folder %q", key)
		}
		value = strings.TrimSpace(value)
		if value == "idle" {
			idle++
			modes[role] = mailclient.FolderMode{Idle: true, Interval: 15 * time.Minute}
			continue
		}
		d, err := time.ParseDuration(value)
		if err != nil {
			return nil, fmt.Errorf("sync.%s: %w", key, err)
		}
		if d < minPollInterval {
			return nil, fmt.Errorf("sync.%s: interval must be at least %s", key, minPollInterval)
		}
		modes[role] = mailclient.FolderMode{Interval: d}
	}
	if idle > maxIdleFolders {
		return nil, fmt.Errorf("at most %d folders may use idle, got %d", maxIdleFolders, idle)
	}
	for _, role := range mailclient.SyncedRoles {
		if _, ok := modes[role]; !ok {
			modes[role] = mailclient.FolderMode{Interval: 15 * time.Minute}
		}
	}
	return modes, nil
}

func isSyncedRole(role mailclient.Role) bool {
	for _, r := range mailclient.SyncedRoles {
		if r == role {
			return true
		}
	}
	return false
}

func (c *Config) PostProcess() (err error) {
	c.displaynameTemplate, err = template.New("displayname").Parse(c.DisplaynameTemplate)
	if err != nil {
		return err
	}
	c.modes, err = ParseSyncModes(c.Sync)
	if err != nil {
		return err
	}
	if c.MaxRoomRecipients <= 0 {
		c.MaxRoomRecipients = 50
	}
	if c.Backfill.MaxInitialMessages <= 0 {
		c.Backfill.MaxInitialMessages = 200
	}
	return nil
}

func upgradeConfig(helper up.Helper) {
	helper.Copy(up.Str, "displayname_template")
	helper.Copy(up.Map, "sync")
	helper.Copy(up.Int, "backfill", "max_initial_messages")
	helper.Copy(up.Int, "max_room_recipients")
}

func (ec *EmailConnector) GetConfig() (string, any, up.Upgrader) {
	return ExampleConfig, &ec.Config, up.SimpleUpgrader(upgradeConfig)
}

type DisplaynameParams struct {
	Name    string
	Address string
}

func (c *Config) FormatDisplayname(name, address string) string {
	var buf strings.Builder
	_ = c.displaynameTemplate.Execute(&buf, DisplaynameParams{Name: name, Address: address})
	return buf.String()
}
