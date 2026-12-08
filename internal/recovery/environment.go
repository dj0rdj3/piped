package recovery

import (
	"errors"
	"path/filepath"

	"piped/internal/config"
)

// CheckEnvironment fences bare-install startup against ambient overrides that
// would reopen another database or use a different deployment key after restore.
func CheckEnvironment(envFile string) error {
	restored, err := config.LoadFileConfiguration(envFile)
	if err != nil {
		return err
	}
	return checkEnvironment(envFile, restored)
}

func checkEnvironment(envFile string, restored *config.Configuration) error {
	effective, err := config.LoadConfiguration(envFile)
	if err != nil {
		return err
	}
	conflict := restored.DatabaseDriver != effective.DatabaseDriver || restored.DatabaseDSN != effective.DatabaseDSN || filepath.Clean(restored.DatabasePath) != filepath.Clean(effective.DatabasePath) || filepath.Clean(restored.DataDirectory) != filepath.Clean(effective.DataDirectory)
	for _, paths := range [][2]string{{restored.PluginDirectory, effective.PluginDirectory}, {restored.PluginDataDirectory, effective.PluginDataDirectory}} {
		if paths[1] != "" && filepath.Clean(paths[0]) != filepath.Clean(paths[1]) {
			conflict = true
		}
	}
	// Vaults expose no raw key. Authenticate a dedicated, non-secret probe instead.
	sealed := effective.Vault.Seal("recovery:environment-key", []byte("restored installation"))
	plain, keyErr := restored.Vault.Open("recovery:environment-key", sealed)
	clear(plain)
	clear(sealed)
	if conflict || keyErr != nil {
		return errors.New("restore completed or remains pending, but environment settings override its database, encryption key, or managed paths; align those settings before starting Piped")
	}
	return nil
}
