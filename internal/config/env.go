package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"

	"piped/internal/capacity"
	"piped/internal/secrets"
	"piped/pluginapi"
)

const envKey = "PIPED_ENCRYPTION_KEY"

type Configuration struct {
	PluginDataDirectory string
	PluginDirectory     string
	PluginCAFile        string
	PluginApprovals     map[string]string
	Vault               *secrets.Vault
	DatabaseDriver      string
	DatabaseDSN         string
	DataDirectory       string
	DatabasePath        string
	ListenAddress       string
	PublicURL           string
	LogRetentionDays    int
	MinimumFreeDiskMiB  uint32
	SSHHostKeyApproval  bool
	TrustedProxies      []netip.Prefix
}

// configurationFromValues validates the effective values after source precedence
// has been resolved; environment overrides never bypass typed validation.
func configurationFromValues(values map[string][]byte) (*Configuration, error) {
	configuration := &Configuration{
		PluginDirectory:     "/var/lib/piped/plugins",
		PluginDataDirectory: "/var/lib/piped/plugin-data",
		PluginApprovals:     map[string]string{},
		DatabaseDriver:      "sqlite",
		DataDirectory:       "/var/lib/piped",
		DatabasePath:        "/var/lib/piped/piped.db",
		ListenAddress:       "127.0.0.1:8080",
		PublicURL:           "http://127.0.0.1:8080",
		LogRetentionDays:    30,
		MinimumFreeDiskMiB:  capacity.DefaultMinimumMiB,
		SSHHostKeyApproval:  true,
		TrustedProxies:      []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
	}
	databasePath := ""
	var err error
	for _, setting := range settingNames {
		value, present := values[setting]
		if !present {
			continue
		}
		switch setting {
		case envKey:
			key := make([]byte, base64.StdEncoding.DecodedLen(len(value)))
			defer clear(key)
			n, err := base64.StdEncoding.Strict().Decode(key, value)
			if err != nil {
				return nil, errors.New("PIPED_ENCRYPTION_KEY must be a base64-encoded 32-byte random key")
			}
			vault, err := secrets.New(key[:n])
			if err != nil {
				return nil, err
			}
			configuration.Vault = vault
		case "PIPED_DATABASE_DRIVER":
			if len(value) > 0 {
				configuration.DatabaseDriver = string(value)
			}
		case "PIPED_DATABASE_DSN":
			configuration.DatabaseDSN = string(value)
		case "PIPED_DATABASE_PATH":
			databasePath = string(value)
		case "PIPED_DATA_DIRECTORY":
			if len(value) > 0 {
				configuration.DataDirectory = string(value)
			}
		case "PIPED_LISTEN":
			if len(value) > 0 {
				configuration.ListenAddress = string(value)
			}
		case "PIPED_PUBLIC_URL":
			if len(value) > 0 {
				configuration.PublicURL = string(value)
			}
		case "PIPED_TRUSTED_PROXIES":
			configuration.TrustedProxies, err = parseTrustedProxies(string(value))
			if err != nil {
				return nil, err
			}
		case "PIPED_LOG_RETENTION_DAYS":
			if len(value) > 0 {
				parsed, err := strconv.Atoi(string(value))
				if err != nil || parsed < 1 || parsed > 36500 {
					return nil, errors.New("PIPED_LOG_RETENTION_DAYS must be between 1 and 36500")
				}
				configuration.LogRetentionDays = parsed
			}
		case "PIPED_MIN_FREE_DISK_MIB":
			configuration.MinimumFreeDiskMiB, err = ParseMinimumFreeDiskMiB(string(value))
			if err != nil {
				return nil, err
			}
		case "PIPED_SSH_HOST_KEY_APPROVAL":
			switch string(value) {
			case "", "true":
				configuration.SSHHostKeyApproval = true
			case "false":
				configuration.SSHHostKeyApproval = false
			default:
				return nil, errors.New("PIPED_SSH_HOST_KEY_APPROVAL must be true or false")
			}
		case "PIPED_PLUGIN_DATA_DIRECTORY":
			configuration.PluginDataDirectory = string(value)
		case "PIPED_PLUGIN_CA_FILE":
			configuration.PluginCAFile = string(value)
		case "PIPED_PLUGIN_DIRECTORY":
			configuration.PluginDirectory = string(value)
		case "PIPED_PLUGIN_APPROVALS":
			configuration.PluginApprovals, err = pluginapi.ParseApprovals(string(value))
			if err != nil {
				return nil, err
			}
		}
	}
	configuration.DatabasePath = databasePath
	if configuration.DatabasePath == "" {
		configuration.DatabasePath = filepath.Join(configuration.DataDirectory, "piped.db")
	}
	if _, present := values["PIPED_PLUGIN_DIRECTORY"]; !present {
		configuration.PluginDirectory = filepath.Join(configuration.DataDirectory, "plugins")
	}
	if _, present := values["PIPED_PLUGIN_DATA_DIRECTORY"]; !present {
		configuration.PluginDataDirectory = filepath.Join(configuration.DataDirectory, "plugin-data")
	}
	switch configuration.DatabaseDriver {
	case "sqlite":
		if configuration.DatabaseDSN != "" {
			return nil, errors.New("PIPED_DATABASE_DSN must be empty for sqlite; use PIPED_DATABASE_PATH")
		}
	case "postgres", "mariadb", "mysql":
		if configuration.DatabaseDSN == "" {
			return nil, errors.New("PIPED_DATABASE_DSN is required for server databases")
		}
	default:
		return nil, errors.New("PIPED_DATABASE_DRIVER must be sqlite, postgres, mariadb, or mysql")
	}
	return configuration, nil
}

func parseTrustedProxies(value string) ([]netip.Prefix, error) {
	if value == "" {
		return nil, nil
	}
	var prefixes []netip.Prefix
	for entry := range strings.SplitSeq(value, ",") {
		entry = strings.TrimSpace(entry)
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			address, err := netip.ParseAddr(entry)
			if err != nil || address.Zone() != "" {
				return nil, errors.New("PIPED_TRUSTED_PROXIES must contain comma-separated IP addresses or CIDR ranges")
			}
			address = address.Unmap()
			prefix = netip.PrefixFrom(address, address.BitLen())
		}
		if prefix.Addr().Is4In6() {
			if prefix.Bits() < 96 {
				return nil, errors.New("PIPED_TRUSTED_PROXIES has an invalid IPv4-mapped CIDR range")
			}
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes, nil
}

// GenerateEnv creates a new key file exclusively; existing files are never replaced.
func GenerateEnv(path string) error {
	return generateEnv(path, configurationOS{})
}

func generateEnv(path string, files configurationFiles) error {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	defer clear(key)
	data := []byte("# Environment variables override matching .env values.\n" + envKey + "=" + base64.StdEncoding.EncodeToString(key) + "\n" +
		"PIPED_DATABASE_DRIVER=sqlite\n" +
		"PIPED_DATABASE_DSN=\n" +
		"PIPED_DATA_DIRECTORY=/var/lib/piped\n" +
		"PIPED_DATABASE_PATH=\n" +
		"PIPED_LISTEN=127.0.0.1:8080\n" +
		"PIPED_PUBLIC_URL=http://127.0.0.1:8080\n" +
		"PIPED_TRUSTED_PROXIES=127.0.0.0/8\n" +
		"PIPED_LOG_RETENTION_DAYS=30\n" +
		"PIPED_MIN_FREE_DISK_MIB=256\n" +
		"PIPED_SSH_HOST_KEY_APPROVAL=true\n" +
		"PIPED_PLUGIN_DATA_DIRECTORY=/var/lib/piped/plugin-data\n" +
		"PIPED_PLUGIN_CA_FILE=\n" +
		"PIPED_PLUGIN_DIRECTORY=/var/lib/piped/plugins\n" +
		"PIPED_PLUGIN_APPROVALS=\n")
	defer clear(data)
	f, err := files.CreatePrivate(path)
	if err != nil {
		return fmt.Errorf("create encryption .env: %w", err)
	}
	// Remove an incomplete file so it cannot be mistaken for a usable key file.
	ok := false
	defer func() {
		_ = f.Close()
		if !ok {
			_ = files.Remove(path)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	ok = true
	return nil
}

// ParseMinimumFreeDiskMiB is also used before a restore has a destination file.
// Restore must not parse ambient source encryption keys or database settings.
func ParseMinimumFreeDiskMiB(value string) (uint32, error) {
	if value == "" {
		return capacity.DefaultMinimumMiB, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 0 || parsed > 1048576 {
		return 0, errors.New("PIPED_MIN_FREE_DISK_MIB must be between 0 and 1048576")
	}
	return uint32(parsed), nil
}
