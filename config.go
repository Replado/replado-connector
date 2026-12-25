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

func readConfigFile(path string) (*Config, error) {
	b, err := readPatiently(path)
	if err != nil {
		return nil, err
	}
	c := &Config{}
	if json.Unmarshal(b, c) != nil {
		return nil, errDamagedConfig
	}
	return c, nil
}

func readConfig() (*Config, error) {
	c, err := readConfigFile(configPath())
	if os.IsNotExist(err) || err == errDamagedConfig {
		fresh, problem := readConfigFile(freshPath(configPath()))
		if !os.IsNotExist(problem) {
			c, err = fresh, problem
		}
	}
	switch {
	case err == nil:
		return c, nil
	case os.IsNotExist(err):
		return &Config{}, nil
	case err == errDamagedConfig:
		return &Config{}, err
	case os.IsPermission(err):
		return &Config{}, errf("Dieser Benutzer darf die Einstellungen in %s nicht lesen. Bitte den Connector mit dem Benutzer öffnen, der ihn eingerichtet hat.", appDir())
	}
	return &Config{}, errf("Die Einstellungen lassen sich gerade nicht lesen (%v). Bitte gleich noch einmal versuchen.", cause(err))
}

func finishInterruptedSave() error {
	_, err := readConfigFile(configPath())
	if !os.IsNotExist(err) && err != errDamagedConfig {
		return nil
	}
	if _, unfinished := readConfigFile(freshPath(configPath())); unfinished != nil {
		return nil
	}
	if err == errDamagedConfig {
		if err := setAside(configPath()); err != nil {
			return err
		}
	}
	return moveFile(freshPath(configPath()), configPath(), configPatience)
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
	if err := finishInterruptedSave(); err != nil {
		return &Config{}, notSaved(err)
	}
	c, err := readConfig()
	if err != nil {
		return c, err
	}
	if err := change(c); err != nil {
		return c, err
	}
	return c, c.save()
}

func setAside(path string) error {
	err := moveFile(path, path+".defekt", configPatience)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func setConfigAside() error {
	for _, path := range []string{configPath(), freshPath(configPath())} {
		if err := setAside(path); err != nil {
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
