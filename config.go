package main

import (
	"bytes"
	"encoding/json"
	"io/ioutil"
	"os"
	"path/filepath"
	"time"
)

var configPatience = 3 * time.Second

var errDamagedConfig = errf("Die Einstellungen dieses Rechners sind beschädigt. Bitte melden Sie sich neu an und geben Sie Ihre Ordner noch einmal frei.")

type Folder struct {
	Path         string `json:"path"`
	Confirmed    bool   `json:"confirmed"`
	Confirmation string `json:"confirmation"`
	ConfirmedAt  string `json:"confirmed_at"`
}

type Config struct {
	Server      string   `json:"server"`
	Account     string   `json:"account,omitempty"`
	ConnectorID string   `json:"connector_id,omitempty"`
	Secret      string   `json:"secret,omitempty"`
	SignedOut   bool     `json:"signed_out,omitempty"`
	Folders     []Folder `json:"folders,omitempty"`
	Known       []Known  `json:"known,omitempty"`
	RescanAt    int64    `json:"rescan_at,omitempty"`
}

func configPath() string { return filepath.Join(appDir(), "connector.json") }

func readPatiently(path string) (b []byte, err error) {
	err = whileBusy(time.Now().Add(configPatience), func() error {
		b, err = ioutil.ReadFile(path)
		return err
	})
	return b, err
}

func readConfig() (*Config, error) {
	b, err := readPatiently(configPath())
	if os.IsNotExist(err) {
		b, err = readPatiently(freshPath(configPath()))
	}
	if os.IsNotExist(err) {
		return &Config{}, nil
	}
	if err != nil {
		return &Config{}, errf("Die Einstellungen lassen sich gerade nicht lesen (%v). Bitte gleich noch einmal versuchen.", cause(err))
	}
	c := &Config{}
	if json.Unmarshal(b, c) != nil {
		return &Config{}, errDamagedConfig
	}
	return c, nil
}

func loadConfig() *Config {
	c, _ := readConfig()
	return c
}

func (c *Config) save() error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err = writeFresh(configPath(), bytes.NewReader(b), 0600); err == nil {
		err = useFresh(configPath(), configPatience)
	}
	if err != nil {
		return notSaved(err)
	}
	return nil
}

func notSaved(err error) error {
	return errf("Die Einstellungen ließen sich nicht speichern (%v). Bitte noch einmal versuchen.", cause(err))
}

func updateConfig(change func(c *Config) error) (*Config, error) {
	unlock, err := lockPath(configPath()+".lock", 3*configPatience)
	if err != nil {
		return &Config{}, notSaved(err)
	}
	defer unlock()
	c, err := readConfig()
	if err != nil {
		return c, err
	}
	if err := change(c); err != nil {
		return c, err
	}
	return c, c.save()
}

func setConfigAside() error {
	for _, path := range []string{configPath(), freshPath(configPath())} {
		if err := moveFile(path, configPath()+".defekt", configPatience); err != nil && !os.IsNotExist(err) {
			return notSaved(err)
		}
	}
	return nil
}

func (c *Config) confirmedPaths() []string {
	var paths []string
	for _, f := range c.Folders {
		if f.Confirmed && f.Confirmation != "" {
			paths = append(paths, f.Path)
		}
	}
	return paths
}
