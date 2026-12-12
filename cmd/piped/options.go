package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"piped/internal/config"
	"piped/internal/httpserver"
)

type cliOptions struct {
	command              string
	envFile              string
	database             string
	listen               string
	publicURL            string
	development          bool
	username             string
	passwordStdin        bool
	keyName              string
	keyScopes            string
	keyLifetime          time.Duration
	keyJSON              bool
	keyRevoke            string
	updateContainer      string
	updateDirectory      string
	updateStateDirectory string
	dockerSocket         string
	composeDirectory     string
	updaterCompanion     string
	updaterHandoff       string
	recoveryFile         string
	passphraseStdin      bool
	restoreTargetConfig  string
	checkpointAction     string
	checkpointVersion    string
	checkpointSchema     string
}

func parseOptions(args []string, output io.Writer) (cliOptions, error) {
	options := cliOptions{command: "serve", envFile: os.Getenv("PIPED_ENV_FILE")}
	if options.envFile == "" {
		options.envFile = "/var/lib/piped/.env"
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		options.command, args = args[0], args[1:]
	}
	switch options.command {
	case "serve", "register", "keygen", "version", "healthcheck", "updater", "export", "restore", "database-version", "update-checkpoint", "diagnose":
	case "init-admin", "api-key":
		if !httpserver.DevelopmentBuild {
			return options, errors.New("this setup command is available only in piped-dev")
		}
	default:
		return options, errors.New("unknown command; run piped, piped register, or piped keygen")
	}

	flags := flag.NewFlagSet(options.command, flag.ContinueOnError)
	flags.SetOutput(output)
	if options.command == "update-checkpoint" {
		flags.StringVar(&options.checkpointAction, "action", "", "private updater checkpoint operation")
		flags.StringVar(&options.checkpointVersion, "target-version", "", "verified candidate release")
		flags.StringVar(&options.checkpointSchema, "target-schema", "", "verified candidate schema fingerprint")
	}
	if options.command == "updater" {
		flags.StringVar(&options.updateContainer, "container", "piped", "Piped container to update")
		flags.StringVar(&options.updateDirectory, "directory", "/var/lib/piped", "Piped's shared private data directory")
		flags.StringVar(&options.updateStateDirectory, "state-directory", "/tmp/piped-updater", "private updater recovery directory outside the application's mounts")
		flags.StringVar(&options.dockerSocket, "docker-socket", "/var/run/docker.sock", "local Docker Engine socket")
		flags.StringVar(&options.composeDirectory, "compose-directory", "", "operator-mounted Compose project directory for integrated image pins")
	}
	if options.command == "updater" {
		flags.StringVar(&options.updaterCompanion, "updater-container", "", "trusted companion container to replace with the application")
		flags.StringVar(&options.updaterHandoff, "handoff", "", "internal companion handoff operation")
	}
	if options.command == "serve" {
		flags.StringVar(&options.recoveryFile, "restore", "", "restore an encrypted archive into a bare installation, then start")
	}
	if options.command == "export" || options.command == "restore" || options.command == "serve" {
		flags.BoolVar(&options.passphraseStdin, "passphrase-stdin", false, "read the recovery passphrase from standard input")
	}
	if options.command == "restore" || options.command == "serve" {
		flags.StringVar(&options.restoreTargetConfig, "target-config", "", "private destination database settings for unattended restore")
	}
	flags.Usage = func() {
		binary := "piped"
		if httpserver.DevelopmentBuild {
			binary = "piped-dev"
		}
		if options.command == "serve" {
			fmt.Fprintln(output, "Usage:", binary)
			fmt.Fprintln(output, "      ", binary, "register")
			fmt.Fprintln(output, "      ", binary, "keygen")
			fmt.Fprintln(output, "      ", binary, "export [--passphrase-stdin] FILE")
			fmt.Fprintln(output, "      ", binary, "restore [--passphrase-stdin] FILE")
			fmt.Fprintln(output, "      ", binary, "database-version")
			fmt.Fprintln(output, "      ", binary, "diagnose")
			fmt.Fprintln(output, "\nRun without a command to start the server. Configuration: /var/lib/piped/.env (override with PIPED_ENV_FILE).")
			if httpserver.DevelopmentBuild {
				fmt.Fprintln(output, "Development setup: init-admin, api-key. Flags override .env for this invocation.")
			}
		} else {
			fmt.Fprintln(output, "Usage:", binary, options.command)
		}
		flags.PrintDefaults()
	}
	if httpserver.DevelopmentBuild {
		flags.StringVar(&options.envFile, "env-file", options.envFile, "temporary .env file override")
		if options.command != "keygen" {
			flags.StringVar(&options.database, "db", "", "temporary SQLite database path override")
		}
		if options.command == "serve" {
			flags.BoolVar(&options.development, "development", false, "enable loopback-only development integrations")
			flags.StringVar(&options.listen, "listen", "", "temporary listen address override")
			flags.StringVar(&options.publicURL, "public-url", "", "temporary public origin override")
		}
	}
	if options.command == "init-admin" {
		flags.StringVar(&options.username, "username", "admin", "initial administrator username")
		flags.BoolVar(&options.passwordStdin, "password-stdin", false, "read the password from standard input (required)")
	}
	if options.command == "api-key" {
		flags.StringVar(&options.username, "username", "", "existing app user who owns the key (required)")
		flags.StringVar(&options.keyName, "name", "Development", "API key label")
		flags.StringVar(&options.keyScopes, "scopes", "users:read,credentials:read,hosts:read", "comma-separated development API scopes")
		flags.DurationVar(&options.keyLifetime, "ttl", 7*24*time.Hour, "key lifetime (1h to 2160h)")
		flags.BoolVar(&options.keyJSON, "json", false, "return key metadata and token as JSON for internal automation")
		flags.StringVar(&options.keyRevoke, "revoke", "", "revoke a development key by ID")
	}
	if err := flags.Parse(args); err != nil {
		return options, err
	}
	if options.command == "export" || options.command == "restore" {
		if flags.NArg() != 1 {
			return options, errors.New("provide one recovery archive path")
		}
		options.recoveryFile = flags.Arg(0)
	} else if flags.NArg() > 0 {
		return options, errors.New("unexpected positional arguments")
	}
	if options.passphraseStdin && options.recoveryFile == "" {
		return options, errors.New("--passphrase-stdin requires export, restore, or --restore")
	}
	if options.restoreTargetConfig != "" && options.recoveryFile == "" {
		return options, errors.New("--target-config requires restore or --restore")
	}
	emptyOverride := false
	flags.Visit(func(option *flag.Flag) {
		switch option.Name {
		case "db", "listen", "public-url", "env-file":
			emptyOverride = emptyOverride || option.Value.String() == ""
		}
	})
	if emptyOverride {
		return options, errors.New("development configuration overrides must not be empty")
	}
	return options, nil
}

func loadConfiguration(options cliOptions) (*config.Configuration, error) {
	var configuration *config.Configuration
	var err error
	if options.command == "serve" {
		configuration, err = config.LoadConfiguration(options.envFile)
	} else {
		configuration, err = config.LoadSettings(options.envFile)
	}
	if err != nil {
		return nil, err
	}
	if options.database != "" {
		configuration.DatabaseDriver = "sqlite"
		configuration.DatabaseDSN = ""
		configuration.DatabasePath = options.database
	}
	if options.listen != "" {
		configuration.ListenAddress = options.listen
	}
	if options.publicURL != "" {
		configuration.PublicURL = options.publicURL
	}
	if options.command == "serve" {
		if err := httpserver.ValidateConfig(httpserver.Config{
			Listen: configuration.ListenAddress, Origin: configuration.PublicURL,
			Development:    options.development,
			TrustedProxies: configuration.TrustedProxies,
		}); err != nil {
			return nil, err
		}
	}
	return configuration, nil
}
