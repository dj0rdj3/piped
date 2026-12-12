package recovery

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"piped/internal/config"
)

const upgradeDirectory = ".piped-upgrade"

// ValidateInstallationPaths separates managed inputs from updater-owned state
// and plugin reconciliation roots before startup or any recovery cleanup.
func ValidateInstallationPaths(settings *config.Configuration, envFile string) error {
	directory, err := canonicalUpgradePath(settings.DataDirectory)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(directory)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	owned := []string{filepath.Join(directory, upgradeDirectory)}
	for _, entry := range entries {
		if !reservedUpgradeName(entry.Name()) {
			continue
		}
		path, err := canonicalUpgradePath(filepath.Join(directory, entry.Name()))
		if err != nil {
			return err
		}
		owned = append(owned, path)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	for _, suffix := range []string{".previous", ".next", ".update-pending", ".update-handoff"} {
		path, err := canonicalUpgradePath(executable + suffix)
		if err != nil {
			return err
		}
		owned = append(owned, path)
	}
	dataPrefix := strings.TrimSuffix(directory, string(filepath.Separator)) + string(filepath.Separator)
	inputPath := func(name string) (string, error) {
		if name == "" {
			return "", nil
		}
		absolute, err := canonicalUpgradePath(name)
		if err != nil {
			return "", err
		}
		entry, _, _ := strings.Cut(strings.TrimPrefix(absolute, dataPrefix), string(filepath.Separator))
		reservedEntry := strings.HasPrefix(absolute, dataPrefix) && reservedUpgradeName(entry)
		if reservedEntry {
			return "", errors.New("application, configuration, database, CA and plugin paths must stay outside private updater state")
		}
		for _, path := range owned {
			if absolute == path || strings.HasPrefix(absolute, path+string(filepath.Separator)) {
				return "", errors.New("managed installation inputs cannot overlap updater-owned paths")
			}
		}
		return absolute, nil
	}
	files := []string{envFile, executable}
	if settings.DatabaseDriver == "sqlite" {
		files = append(files, settings.DatabasePath)
	}
	protected := append([]string(nil), owned...)
	for _, name := range files {
		absolute, err := inputPath(name)
		if err != nil {
			return err
		}
		if absolute != "" {
			protected = append(protected, absolute)
		}
	}
	if _, err := inputPath(settings.PluginCAFile); err != nil {
		return err
	}
	for _, directory := range []string{settings.PluginDirectory, settings.PluginDataDirectory} {
		if directory == "" {
			continue
		}
		absolute, err := inputPath(directory)
		if err != nil {
			return err
		}
		for _, name := range protected {
			if name == absolute || strings.HasPrefix(name, strings.TrimSuffix(absolute, string(filepath.Separator))+string(filepath.Separator)) {
				return errors.New("plugin directories cannot contain configuration, the database, the application executable, or the private update checkpoint")
			}
		}
	}
	return nil
}

func reservedUpgradeName(name string) bool {
	return name == upgradeDirectory || name == ".piped-update.sock" || name == ".piped-update.lock" || strings.HasPrefix(name, ".piped-update-") || strings.HasPrefix(name, ".piped-plugins-")
}

// Resolve existing ancestors too, so an absent child beneath a symlink cannot
// conceal overlap with the live database or the backup's own staging directory.
func canonicalUpgradePath(name string) (string, error) {
	absolute, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	ancestor := absolute
	for {
		resolved, err := filepath.EvalSymlinks(ancestor)
		if err == nil {
			relative, err := filepath.Rel(ancestor, absolute)
			if err != nil {
				return "", err
			}
			return filepath.Join(resolved, relative), nil
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(ancestor) == ancestor {
			return "", err
		}
		ancestor = filepath.Dir(ancestor)
	}
}
