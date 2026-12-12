package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

const maxConfigurationBytes = 4096

var settingNames = []string{
	envKey, "PIPED_DATABASE_DRIVER", "PIPED_DATABASE_DSN", "PIPED_DATA_DIRECTORY",
	"PIPED_DATABASE_PATH", "PIPED_LISTEN", "PIPED_PUBLIC_URL", "PIPED_TRUSTED_PROXIES",
	"PIPED_LOG_RETENTION_DAYS", "PIPED_MIN_FREE_DISK_MIB", "PIPED_SSH_HOST_KEY_APPROVAL", "PIPED_PLUGIN_DATA_DIRECTORY",
	"PIPED_PLUGIN_CA_FILE", "PIPED_PLUGIN_DIRECTORY", "PIPED_PLUGIN_APPROVALS",
}

// IsRuntimeSetting identifies the supported file/environment namespace. Tooling
// uses the same list to keep deployment settings out of isolated test processes.
func IsRuntimeSetting(name string) bool { return slices.Contains(settingNames, name) }

type environmentLookup func(string) (string, bool)

// LoadConfiguration resolves environment > private file > defaults and requires
// a deployment key. An existing file must still be private and well formed.
func LoadConfiguration(path string) (*Configuration, error) {
	return settingsFrom(path, configurationOS{}, os.LookupEnv, true)
}

// LoadSettings supports setup before a deployment key has been configured.
func LoadSettings(path string) (*Configuration, error) {
	return settingsFrom(path, configurationOS{}, os.LookupEnv, false)
}

// LoadFileConfiguration authenticates an archived or published recovery file
// without allowing the invoking process's environment to replace its key or DSN.
func LoadFileConfiguration(path string) (*Configuration, error) {
	return settingsFrom(path, configurationOS{}, nil, true)
}

// LoadFileSettings honors an explicit restore target file independently of the
// source installation's environment. The target does not need a deployment key.
func LoadFileSettings(path string) (*Configuration, error) {
	return loadSettings(path, configurationOS{})
}

func loadSettings(path string, files configurationFiles) (*Configuration, error) {
	return settingsFrom(path, files, nil, false)
}

func settingsFrom(path string, files configurationFiles, lookup environmentLookup, required bool) (*Configuration, error) {
	settings, document, err := loadDocument(path, files, lookup, required)
	clear(document)
	return settings, err
}

// LoadConfigurationDocument freezes effective file and environment values for
// encrypted export. The document includes secrets; its caller must clear it.
func LoadConfigurationDocument(path string) (*Configuration, []byte, error) {
	return loadDocument(path, configurationOS{}, os.LookupEnv, true)
}

func loadDocument(path string, files configurationFiles, lookup environmentLookup, required bool) (*Configuration, []byte, error) {
	data, err := readConfigurationFile(path, files)
	if err != nil {
		return nil, nil, err
	}
	defer clear(data)
	values, err := configurationValues(data)
	if err != nil {
		return nil, nil, err
	}
	defer clearConfigurationValues(values)
	if lookup != nil {
		for _, name := range settingNames {
			value, present := lookup(name)
			if !present {
				continue
			}
			if len(value) > maxConfigurationBytes || strings.ContainsAny(value, "\x00\r\n") {
				return nil, nil, errors.New("environment settings must be bounded values without control characters")
			}
			clear(values[name])
			values[name] = []byte(value)
		}
	}
	settings, err := configurationFromValues(values)
	if err != nil {
		return nil, nil, err
	}
	if required && settings.Vault == nil {
		return nil, nil, errors.New("PIPED_ENCRYPTION_KEY is required in the environment or .env (create a private file with piped keygen)")
	}
	document, err := configurationDocument(values)
	if err != nil {
		return nil, nil, err
	}
	return settings, document, nil
}

func readConfigurationFile(path string, files configurationFiles) ([]byte, error) {
	info, err := files.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read .env file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New(".env must be a regular, private file (chmod 600); symlinks are not allowed")
	}
	file, err := files.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		return nil, errors.New(".env changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxConfigurationBytes+1))
	if err != nil {
		clear(data)
		return nil, err
	}
	if len(data) > maxConfigurationBytes {
		clear(data)
		return nil, errors.New(".env file is too large")
	}
	return data, nil
}

func configurationValues(data []byte) (values map[string][]byte, resultErr error) {
	values = make(map[string][]byte)
	defer func(loaded map[string][]byte) {
		if resultErr != nil {
			clearConfigurationValues(loaded)
		}
	}(values)
	for line := range bytes.Lines(data) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		name, value, found := bytes.Cut(line, []byte("="))
		if !found {
			return nil, errors.New("invalid .env assignment")
		}
		setting := string(bytes.TrimSpace(name))
		if _, present := values[setting]; present {
			return nil, errors.New("duplicate .env assignment")
		}
		if !IsRuntimeSetting(setting) {
			return nil, errors.New("unsupported .env setting")
		}
		value = bytes.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		if bytes.ContainsAny(value, "\x00\r\n") {
			return nil, errors.New(".env values must not contain control characters")
		}
		values[setting] = bytes.Clone(value)
	}
	return values, nil
}

func clearConfigurationValues(values map[string][]byte) {
	for _, value := range values {
		clear(value)
	}
}

func configurationDocument(values map[string][]byte) ([]byte, error) {
	var document []byte
	for _, name := range settingNames {
		value, present := values[name]
		if !present {
			continue
		}
		if len(document) != 0 {
			document = append(document, '\n')
		}
		document = append(document, name...)
		document = append(document, '=')
		quoted := !bytes.Equal(value, bytes.TrimSpace(value)) || len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[len(value)-1] == value[0]
		if quoted {
			document = append(document, '"')
		}
		document = append(document, value...)
		if quoted {
			document = append(document, '"')
		}
	}
	if len(document) > maxConfigurationBytes {
		clear(document)
		return nil, errors.New("effective configuration is too large")
	}
	return document, nil
}
