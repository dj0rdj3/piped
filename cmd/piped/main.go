package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"piped/internal/auth"
	"piped/internal/capacity"
	"piped/internal/config"
	"piped/internal/httpserver"
	"piped/internal/lifecycle"
	"piped/internal/plugins"
	"piped/internal/recovery"
	"piped/internal/store"
	"piped/internal/update"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "piped:", err)
		os.Exit(1)
	}
}

func run(args []string, input io.Reader, output io.Writer) error {
	return runWithStartup(args, input, output, defaultStartup())
}

func runWithStartup(args []string, input io.Reader, output io.Writer, startup startupDependencies) error {
	options, err := parseOptions(args, output)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if options.command == "version" {
		schema, err := startup.schema()
		if err != nil {
			return err
		}
		return json.NewEncoder(output).Encode(update.Metadata{Version: update.Version, Schema: schema})
	}
	if options.command == "update-checkpoint" {
		return runUpdateCheckpoint(options, output)
	}
	if options.command == "diagnose" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT)
		defer stop()
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return diagnose(ctx, options.envFile, output)
	}
	if options.command == "updater" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT)
		defer stop()
		settings, err := config.LoadSettings(options.envFile)
		if err != nil {
			return err
		}
		ctx = capacity.WithMonitor(ctx, capacity.Watch(ctx, settings.MinimumFreeDiskMiB, options.updateDirectory, options.updateStateDirectory))
		return update.DockerUpdater(ctx, update.DockerOptions{Container: options.updateContainer, Directory: options.updateDirectory, StateDirectory: options.updateStateDirectory, Socket: options.dockerSocket, ComposeDirectory: options.composeDirectory, Companion: options.updaterCompanion, Handoff: options.updaterHandoff})
	}
	if options.command == "keygen" {
		if err := config.GenerateEnv(options.envFile); err != nil {
			return err
		}
		_, err := fmt.Fprintln(output, "Created private .env configuration. Back it up separately from the database.")
		return err
	}
	if options.command == "export" || options.command == "restore" || options.command == "database-version" || options.recoveryFile != "" {
		if err := runRecovery(options, input, output); err != nil {
			return err
		}
		if options.command != "serve" {
			return nil
		}
		args = withoutRecoveryArguments(args)
	}
	if options.command == "init-admin" && !options.passwordStdin {
		return errors.New("use --password-stdin; passwords must not be command-line arguments")
	}
	if options.command == "serve" {
		if err := recovery.Resume(context.Background(), options.envFile); err != nil {
			return err
		}
	}
	configuration, err := loadConfiguration(options)
	if err != nil {
		return err
	}
	if options.command == "serve" {
		if err := recovery.ValidateInstallationPaths(configuration, options.envFile); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT)
	defer stop()
	if options.command == "healthcheck" {
		probe, err := recovery.UpgradeProbe(options.envFile)
		if err != nil {
			return err
		}
		return update.HealthcheckWithProbe(ctx, configuration.ListenAddress, update.Version, probe)
	}
	if options.command == "serve" {
		paths := []string{configuration.DataDirectory, configuration.PluginDataDirectory}
		if configuration.DatabaseDriver == "sqlite" {
			paths = append(paths, filepath.Dir(configuration.DatabasePath))
		}
		ctx = capacity.WithMonitor(ctx, capacity.Watch(ctx, configuration.MinimumFreeDiskMiB, paths...))
	}
	if options.command == "serve" && !httpserver.DevelopmentBuild && update.Version != "development" && os.Getenv("PIPED_UPDATE_CHILD") != "1" && os.Getenv("PIPED_CONTAINER") != "1" {
		binary, err := startup.executable()
		if err != nil {
			return err
		}
		return startup.supervise(ctx, binary, configuration.DataDirectory, configuration.ListenAddress, args)
	}
	upgradeGate := new(recovery.UpgradeGate)
	if options.command == "serve" {
		ctx, upgradeGate, err = recovery.UpgradeStartup(ctx, options.envFile, update.Version)
		if err != nil {
			return err
		}
	}
	db, err := startup.database(ctx, store.Config{
		Driver: configuration.DatabaseDriver, Path: configuration.DatabasePath, DSN: configuration.DatabaseDSN,
	})
	if err != nil {
		return err
	}
	defer db.Close()
	// The build constant also removes key issuance from the production binary;
	// rejecting the command in parseOptions alone would leave this code linked.
	if httpserver.DevelopmentBuild && options.command == "api-key" {
		ctx, cancel := context.WithTimeout(ctx, lifecycle.StorageTimeout)
		defer cancel()
		if options.keyRevoke != "" {
			decoded, err := hex.DecodeString(options.keyRevoke)
			if err != nil || len(decoded) != 16 {
				return errors.New("invalid API key ID")
			}
			if err := store.RevokeLocalAPIKey(ctx, db, options.keyRevoke); err != nil {
				return err
			}
			if options.keyJSON {
				return json.NewEncoder(output).Encode(map[string]bool{"revoked": true})
			}
			_, err = fmt.Fprintln(output, "Revoked development API key")
			return err
		}
		name, err := auth.NormalizeUsername(options.username)
		if err != nil {
			return err
		}
		user, err := db.UserByName(ctx, name)
		if err != nil {
			return err
		}
		key, token, err := auth.NewAPIKey(user.User, options.keyName, strings.Split(options.keyScopes, ","), options.keyLifetime)
		if err != nil {
			return err
		}
		if err := store.CreateLocalAPIKey(ctx, db, user, key, auth.TokenHash(token)); err != nil {
			return err
		}
		if options.keyJSON {
			err = json.NewEncoder(output).Encode(struct {
				Key   store.APIKey `json:"key"`
				Token string       `json:"token"`
			}{Key: key, Token: token})
		} else {
			_, err = fmt.Fprintln(output, token)
		}
		if err != nil {
			// Clean up keys whose token could not be written.
			cleanupCtx, cancel := context.WithTimeout(context.Background(), lifecycle.StorageTimeout)
			defer cancel()
			err = errors.Join(err, store.RevokeLocalAPIKey(cleanupCtx, db, key.ID))
		}
		return err
	}
	if options.command == "register" {
		lookup, cancel := context.WithTimeout(ctx, lifecycle.StorageTimeout)
		initialized, err := db.HasUsers(lookup)
		cancel()
		if err != nil {
			return err
		}
		if initialized {
			return store.ErrInitialized
		}
		prompts, err := newTerminalPrompter(ctx, input, output)
		if err != nil {
			return err
		}
		a := auth.New(db)
		return register(ctx, a, prompts, output)
	}
	a := auth.New(db)
	if httpserver.DevelopmentBuild && options.command == "init-admin" {
		password, err := io.ReadAll(io.LimitReader(input, 1025))
		if err != nil {
			return err
		}
		defer clear(password)
		if len(password) > 1024 {
			return errors.New("password input too long")
		}
		secret := strings.TrimSuffix(strings.TrimSuffix(string(password), "\n"), "\r")
		setup, cancel := context.WithTimeout(ctx, lifecycle.StorageTimeout)
		u, err := a.InitAdmin(setup, options.username, secret)
		cancel()
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(output, "Created administrator:", u.Username)
		return err
	}
	assets, err := startup.assets()
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	setup, cancelSetup := context.WithTimeout(ctx, lifecycle.StartupTimeout)
	defer cancelSetup()
	credentialService, err := startup.credentials(setup, db, configuration.Vault)
	if err != nil {
		return err
	}
	hostService, err := startup.hosts(setup, db, configuration.Vault)
	if err != nil {
		return err
	}
	jobService, err := startup.jobs(setup, db, configuration.Vault)
	if err != nil {
		return err
	}
	notificationService, err := startup.notifications(setup, db, configuration.Vault)
	if err != nil {
		return err
	}
	cancelSetup()
	officialUpdates, err := startup.pluginUpdates(configuration.DataDirectory, update.Version)
	if err != nil {
		return err
	}
	pluginManager, err := startup.plugins(ctx, plugins.Config{
		CAFile:    configuration.PluginCAFile,
		Directory: configuration.PluginDirectory, Approvals: configuration.PluginApprovals,
		DataDirectory: configuration.PluginDataDirectory, Store: db, Vault: configuration.Vault,
		Authorize: db.Authorize, Dispatch: httpserver.PluginHostDispatcher(hostService),
		Notify:          notificationService.NotifyPlugin,
		OfficialUpdates: officialUpdates,
	})
	if err != nil {
		return err
	}
	defer pluginManager.Close()
	listener, err := net.Listen("tcp", configuration.ListenAddress)
	if err != nil {
		return err
	}
	defer listener.Close()
	engine, err := startup.executions(ctx, db, configuration.Vault, logger, configuration.LogRetentionDays, !configuration.SSHHostKeyApproval)
	if err != nil {
		return err
	}
	// Join plugin actions before the execution controller releases ownership.
	defer func() {
		pluginManager.Close()
		engine.Close()
	}()
	// Ownership loss stops HTTP admission as well as the execution workers.
	engineStopped := make(chan struct{})
	go func() {
		defer close(engineStopped)
		select {
		case <-engine.Done():
			stop()
		case <-ctx.Done():
		}
	}()
	defer func() {
		stop()
		<-engineStopped
	}()
	handler, err := startup.handler(a, httpserver.Config{
		UpgradeGate:    upgradeGate,
		Updates:        update.NewClient(configuration.DataDirectory, update.Version),
		Plugins:        pluginManager,
		Listen:         configuration.ListenAddress,
		Origin:         configuration.PublicURL,
		TrustedProxies: configuration.TrustedProxies,
		Assets:         assets,
		Logger:         logger,
		Credentials:    credentialService,
		Hosts:          hostService,
		Jobs:           jobService,
		Notifications:  notificationService,
		Executions:     engine,
		Development:    options.development,
	})
	if err != nil {
		return err
	}
	server := &http.Server{
		Addr:    configuration.ListenAddress,
		Handler: handler,
		// Carry the private startup authority while retaining the existing HTTP
		// drain window; signals stop workers without cancelling every request.
		BaseContext:       func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
		ReadHeaderTimeout: lifecycle.HTTPHeaderTimeout,
		ReadTimeout:       lifecycle.RequestTimeout,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 * 1024,
	}
	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		if err := upgradeGate.Wait(ctx, db); err != nil {
			if ctx.Err() == nil {
				logger.Error("update commit gate failed", "error", err)
				stop()
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		engine.StartScheduler()
		pluginManager.StartScheduler()
		httpserver.Cleanup(ctx, db, logger)
	}()
	defer func() {
		stop()
		<-cleanupDone
	}()
	fmt.Fprintln(output, "Piped listening on", configuration.ListenAddress, "- public URL:", configuration.PublicURL)
	return errors.Join(serveHTTP(ctx, stop, server, listener, logger), engine.Err())
}

// Serve failures cancel the same lifecycle as signals. Join HTTP shutdown before
// the caller closes workers and the database; in-flight requests retain their
// graceful drain window and long-lived terminals follow the engine context.
func serveHTTP(ctx context.Context, cancel context.CancelFunc, server *http.Server, listener net.Listener, logger *slog.Logger) error {
	shutdownDone := make(chan struct{})
	context.AfterFunc(ctx, func() {
		defer close(shutdownDone)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), lifecycle.HTTPShutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown failed", "error", err)
			_ = server.Close()
		}
	})
	err := server.Serve(listener)
	cancel()
	<-shutdownDone
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
