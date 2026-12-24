package config

import (
	"errors"
	"fmt"
	"github.com/cloud-barista/cm-honeybee/server/common"
	"github.com/jollaman999/utils/fileutil"
	"github.com/jollaman999/utils/logger"
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type cmHoneybeeConfig struct {
	CMHoneybee struct {
		Listen struct {
			Port string `yaml:"port"`
		} `yaml:"listen"`
		Agent struct {
			Port string `yaml:"port"`
			// Seconds to wait for one agent request made over SSH. Collection on
			// a large source can take a minute or more, so this is generous; it
			// exists to bound a hung agent, not to pace a slow one.
			RequestTimeout string `yaml:"request_timeout"`
		} `yaml:"agent"`
		OpenBao struct {
			// Address of the OpenBao server, e.g. http://openbao:8200. Empty
			// disables OpenBao - secrets stay in the local (SQLite) store.
			// cm-honeybee self-manages OpenBao init/unseal/KV-enable and stores
			// the unseal key + root token RSA-encrypted in its DB.
			Address string `yaml:"address"`
		} `yaml:"openbao"`
		API struct {
			Auth struct {
				// Enabled enforces HTTP Basic Auth on API endpoints when "true".
				Enabled  string `yaml:"enabled"`
				Username string `yaml:"username"`
				Password string `yaml:"password"`
			} `yaml:"auth"`
		} `yaml:"api"`
	} `yaml:"cm-honeybee"`
}

var CMHoneybeeConfig cmHoneybeeConfig
var cmHoneybeeConfigFile = "cm-honeybee.yaml"

// defaultAgentRequestTimeout is the fallback for cm-honeybee.agent.request_timeout
// (seconds) when neither the config file nor the environment sets it.
const defaultAgentRequestTimeout = "600"

const defaultAPIAuthEnabled = "true"

func checkCMHoneybeeConfigFile() error {
	if CMHoneybeeConfig.CMHoneybee.Listen.Port == "" {
		return errors.New("config error: cm-honeybee.listen.port is empty")
	}
	port, err := strconv.Atoi(CMHoneybeeConfig.CMHoneybee.Listen.Port)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("config error: cm-honeybee.listen.port has invalid value")
	}

	if CMHoneybeeConfig.CMHoneybee.Agent.Port == "" {
		return errors.New("config error: cm-honeybee.agent.port is empty")
	}
	port, err = strconv.Atoi(CMHoneybeeConfig.CMHoneybee.Agent.Port)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("config error: cm-honeybee.agent.port has invalid value")
	}

	// Absent from config files written before this option existed, so an empty
	// value takes the default instead of refusing to start.
	if CMHoneybeeConfig.CMHoneybee.Agent.RequestTimeout == "" {
		CMHoneybeeConfig.CMHoneybee.Agent.RequestTimeout = defaultAgentRequestTimeout
	}
	timeout, err := strconv.Atoi(CMHoneybeeConfig.CMHoneybee.Agent.RequestTimeout)
	if err != nil || timeout < 1 {
		return errors.New("config error: cm-honeybee.agent.request_timeout has invalid value")
	}

	if strings.TrimSpace(CMHoneybeeConfig.CMHoneybee.API.Auth.Enabled) == "" {
		CMHoneybeeConfig.CMHoneybee.API.Auth.Enabled = defaultAPIAuthEnabled
	}
	authEnabled, err := strconv.ParseBool(strings.TrimSpace(CMHoneybeeConfig.CMHoneybee.API.Auth.Enabled))
	if err != nil {
		return errors.New("config error: cm-honeybee.api.auth.enabled has invalid value")
	}
	if authEnabled {
		if strings.TrimSpace(CMHoneybeeConfig.CMHoneybee.API.Auth.Username) == "" {
			return errors.New("config error: cm-honeybee.api.auth.username is empty while api.auth.enabled is true")
		}
		if strings.TrimSpace(CMHoneybeeConfig.CMHoneybee.API.Auth.Password) == "" {
			return errors.New("config error: cm-honeybee.api.auth.password is empty while api.auth.enabled is true")
		}
	}

	return nil
}

func getCMHoneybeeDefaultConfig() cmHoneybeeConfig {
	var defaultConfig cmHoneybeeConfig

	defaultConfig.CMHoneybee.Listen.Port = "8081"
	defaultConfig.CMHoneybee.Agent.Port = "8082"
	defaultConfig.CMHoneybee.Agent.RequestTimeout = defaultAgentRequestTimeout
	defaultConfig.CMHoneybee.API.Auth.Enabled = defaultAPIAuthEnabled

	return defaultConfig
}

// resolveEnvRef expands a "${VAR}" reference to the value of the environment
// variable VAR (process environment). A non-reference literal is returned
// unchanged. When s IS a "${VAR}" reference but VAR is unset or empty, it
// returns "" with refUnset=true so the caller can warn instead of silently
// using a default. Mirrors cm-mayfly's common.ResolveEnvRef.
func resolveEnvRef(s string) (value string, refUnset bool) {
	trimmed := strings.TrimSpace(s)
	if strings.HasPrefix(trimmed, "${") && strings.HasSuffix(trimmed, "}") {
		name := strings.TrimSpace(trimmed[2 : len(trimmed)-1])
		if name != "" {
			if v := os.Getenv(name); v != "" {
				return v, false
			}
			return "", true
		}
	}

	return s, false
}

// expandConfigEnvRefs expands ${VAR} references in the loaded config values from
// the process environment. Applied after unmarshal so operators can inject
// endpoints from the environment (e.g. HONEYBEE_VAULT_ADDR) instead
// of committing them to cm-honeybee.yaml. Literals are left unchanged.
func expandConfigEnvRefs() {
	fields := []struct {
		name     string
		ptr      *string
		optional bool // optional fields resolve an unset ${VAR} to "" silently
	}{
		{"cm-honeybee.listen.port", &CMHoneybeeConfig.CMHoneybee.Listen.Port, false},
		{"cm-honeybee.agent.port", &CMHoneybeeConfig.CMHoneybee.Agent.Port, false},
		{"cm-honeybee.agent.request_timeout", &CMHoneybeeConfig.CMHoneybee.Agent.RequestTimeout, true},
		{"cm-honeybee.openbao.address", &CMHoneybeeConfig.CMHoneybee.OpenBao.Address, true},
		{"cm-honeybee.api.auth.enabled", &CMHoneybeeConfig.CMHoneybee.API.Auth.Enabled, true},
		{"cm-honeybee.api.auth.username", &CMHoneybeeConfig.CMHoneybee.API.Auth.Username, true},
		{"cm-honeybee.api.auth.password", &CMHoneybeeConfig.CMHoneybee.API.Auth.Password, true},
	}

	for _, f := range fields {
		value, refUnset := resolveEnvRef(*f.ptr)
		if refUnset && !f.optional {
			logger.Println(logger.WARN, false, "config: "+f.name+
				" references an unset environment variable; using empty value")
		}
		*f.ptr = value
	}
}

// applyConfigEnvOverrides lets operators configure cm-honeybee entirely from the
// environment, without mounting a cm-honeybee.yaml. A non-empty env var wins
// over whatever the config file / defaults provided. This is what lets a stock
// image run with just `environment:` entries (e.g. from cm-mayfly) instead of a
// mounted config file. Runs after expandConfigEnvRefs so both ${VAR} references
// in the file and these direct overrides are honored.
func applyConfigEnvOverrides() {
	set := func(ptr *string, env string) {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			*ptr = v
		}
	}
	c := &CMHoneybeeConfig.CMHoneybee
	set(&c.Listen.Port, "HONEYBEE_LISTEN_PORT")
	set(&c.Agent.Port, "HONEYBEE_AGENT_PORT")
	set(&c.Agent.RequestTimeout, "HONEYBEE_AGENT_REQUEST_TIMEOUT")
	set(&c.OpenBao.Address, "HONEYBEE_VAULT_ADDR")
	set(&c.API.Auth.Enabled, "HONEYBEE_API_AUTH_ENABLED")
	set(&c.API.Auth.Username, "HONEYBEE_API_USERNAME")
	set(&c.API.Auth.Password, "HONEYBEE_API_PASSWORD")
}

func readCMHoneybeeConfigFile() error {
	ex, err := os.Executable()
	if err != nil {
		return err
	}

	exPath := filepath.Dir(ex)
	configDir := exPath + "/conf"
	if !fileutil.IsExist(configDir) {
		configDir = common.RootPath + "/conf"
	}

	data, err := os.ReadFile(configDir + "/" + cmHoneybeeConfigFile)
	if err != nil {
		logger.Println(logger.WARN, false, "can't find the config file ("+cmHoneybeeConfigFile+")"+fmt.Sprintln()+
			"Must be placed in '."+strings.ToLower(common.ModuleName)+"/conf' directory "+
			"under user's home directory or 'conf' directory where running the binary "+
			"or 'conf' directory where placed in the path of '"+common.ModuleROOT+"' environment variable")
		logger.Println(logger.WARN, false, "Using default configuration...")
		CMHoneybeeConfig = getCMHoneybeeDefaultConfig()
	} else {
		err = yaml.Unmarshal(data, &CMHoneybeeConfig)
		if err != nil {
			return err
		}
	}

	// Expand ${VAR} references from the process environment before validation so
	// endpoints can be injected via env (e.g. HONEYBEE_VAULT_ADDR) instead of
	// being committed to the config file. Plain
	// literals are left unchanged, keeping existing configs working. Mirrors
	// cm-mayfly's ${VAR} resolution.
	expandConfigEnvRefs()

	// Native env overrides (HONEYBEE_LISTEN_PORT, HONEYBEE_VAULT_ADDR, ...) so the
	// stock image can be configured entirely from the environment - no mounted
	// cm-honeybee.yaml required. A set env var wins over file/default values.
	applyConfigEnvOverrides()

	err = checkCMHoneybeeConfigFile()
	if err != nil {
		return err
	}

	return nil
}

func prepareCMHoneybeeConfig() error {
	err := readCMHoneybeeConfigFile()
	if err != nil {
		return err
	}

	return nil
}
