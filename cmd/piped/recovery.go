package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"piped/internal/config"
	"piped/internal/recovery"
	"piped/internal/store"
	"piped/internal/update"
)

func runRecovery(options cliOptions, input io.Reader, output io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT)
	defer stop()
	if options.command == "database-version" {
		settings, err := config.LoadConfiguration(options.envFile)
		if err != nil {
			return err
		}
		version, err := store.InspectDatabaseVersion(ctx, store.Config{Driver: settings.DatabaseDriver, Path: settings.DatabasePath, DSN: settings.DatabaseDSN})
		if err != nil {
			return err
		}
		return json.NewEncoder(output).Encode(version)
	}
	passphrase, err := recoveryPassphrase(ctx, options, input, output)
	if err != nil {
		return err
	}
	defer clear(passphrase)
	if options.command == "export" {
		if err := recovery.Export(ctx, options.envFile, options.recoveryFile, update.Version, passphrase); err != nil {
			return err
		}
		_, err = fmt.Fprintln(output, "Created encrypted installation export:", options.recoveryFile)
		return err
	}
	target, err := restoreDatabase(ctx, options, input, output)
	if err != nil {
		return err
	}
	if err := recovery.Restore(ctx, options.recoveryFile, options.envFile, passphrase, target); err != nil {
		return err
	}
	if options.command == "serve" {
		if err := recovery.CheckEnvironment(options.envFile); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(output, "Restored the installation. Browser sessions and development keys were revoked.")
	return err
}

func recoveryPassphrase(ctx context.Context, options cliOptions, input io.Reader, output io.Writer) ([]byte, error) {
	if options.passphraseStdin {
		data, err := io.ReadAll(io.LimitReader(input, 1027))
		if err != nil {
			return nil, err
		}
		value := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
		clear(data)
		if len(value) > 1024 {
			return nil, errors.New("recovery passphrase input is too long")
		}
		return []byte(value), nil
	}
	prompts, err := newTerminalPrompter(ctx, input, output)
	if err != nil {
		return nil, errors.New("recovery requires an interactive terminal or --passphrase-stdin")
	}
	return readRecoveryPassphrase(prompts, options.command == "export")
}

func readRecoveryPassphrase(prompts prompter, confirm bool) ([]byte, error) {
	value, err := prompts.ReadLine("Recovery passphrase: ", true)
	if err != nil {
		return nil, err
	}
	if confirm {
		confirmation, err := prompts.ReadLine("Confirm recovery passphrase: ", true)
		if err != nil {
			return nil, err
		}
		if confirmation != value {
			return nil, errors.New("recovery passphrases do not match")
		}
	}
	return []byte(value), nil
}

// Supervisor children start the restored installation without repeating restore.
func withoutRecoveryArguments(arguments []string) []string {
	result := make([]string, 0, len(arguments))
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		if argument == "--restore" || argument == "-restore" || argument == "--target-config" || argument == "-target-config" {
			index++
			continue
		}
		if strings.HasPrefix(argument, "--target-config=") || strings.HasPrefix(argument, "-target-config=") || strings.HasPrefix(argument, "--restore=") || strings.HasPrefix(argument, "-restore=") || argument == "--passphrase-stdin" || argument == "-passphrase-stdin" || strings.HasPrefix(argument, "--passphrase-stdin=") || strings.HasPrefix(argument, "-passphrase-stdin=") {
			continue
		}
		result = append(result, argument)
	}
	return result
}

func restoreDatabase(ctx context.Context, options cliOptions, input io.Reader, output io.Writer) (store.Config, error) {
	if options.restoreTargetConfig != "" {
		if _, err := os.Lstat(options.restoreTargetConfig); err != nil {
			return store.Config{}, errors.New("restore destination configuration must exist as a private regular file")
		}
		settings, err := config.LoadFileSettings(options.restoreTargetConfig)
		if err != nil {
			return store.Config{}, err
		}
		return store.Config{Driver: settings.DatabaseDriver, DSN: settings.DatabaseDSN}, nil
	}
	prompts, err := newTerminalPrompter(ctx, input, output)
	if err != nil {
		return store.Config{}, errors.New("restore requires an interactive database prompt or --target-config with a private destination configuration")
	}
	return selectRestoreDatabase(prompts)
}

func selectRestoreDatabase(prompts prompter) (store.Config, error) {
	driver, err := prompts.ReadLine("Destination database (sqlite/postgres/mariadb/mysql) [sqlite]: ", false)
	if err != nil {
		return store.Config{}, err
	}
	driver = strings.TrimSpace(driver)
	if driver == "" || driver == "sqlite" {
		return store.Config{Driver: "sqlite"}, nil
	}
	if driver != "postgres" && driver != "mariadb" && driver != "mysql" {
		return store.Config{}, errors.New("choose sqlite, postgres, mariadb, or mysql")
	}
	dsn, err := prompts.ReadLine("New destination DSN (empty Piped database, input hidden): ", true)
	if err != nil {
		return store.Config{}, err
	}
	if dsn == "" {
		return store.Config{}, errors.New("a new destination DSN is required")
	}
	return store.Config{Driver: driver, DSN: dsn}, nil
}
