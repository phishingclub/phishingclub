package main

import (
	"context"
	"flag"
	"fmt"
	golog "log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	// built in zone database so Daily Slots time zones load on any host
	_ "time/tzdata"

	_ "embed"

	ginzap "github.com/gin-contrib/zap"
	"github.com/gin-gonic/gin"
	"github.com/go-errors/errors"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/acme"
	"github.com/phishingclub/phishingclub/app"
	"github.com/phishingclub/phishingclub/build"
	"github.com/phishingclub/phishingclub/cli"
	"github.com/phishingclub/phishingclub/cli/copycmd"
	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/install"
	"github.com/phishingclub/phishingclub/ipdata"
	"github.com/phishingclub/phishingclub/middleware"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/remotebrowser"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/seed"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/sso"
	"github.com/phishingclub/phishingclub/task"
	"github.com/phishingclub/phishingclub/version"
	"github.com/phishingclub/phishingclub/vo"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gorm.io/gorm"
	gormLogger "gorm.io/gorm/logger"
)

const (
	APP_NAME = "Phishing Club"
)

var (
	flagInstall                 = flag.Bool("install", false, "Install as a systemd service (interactive)")
	flagInstallNonInteractive   = flag.Bool("install-non-interactive", false, "Install as a systemd service without interactive prompts")
	flagUpdate                  = flag.Bool("update", false, "Update the application binary and restart the service")
	flagUninstall               = flag.Bool("uninstall", false, "Uninstall the application with confirmation prompt")
	flagUninstallNonInteractive = flag.Bool("uninstall-non-interactive", false, "Uninstall the application without confirmation prompt")
	flagSystemd                 = flag.Bool("systemd", false, "Indicates the application is running as a systemd service, this flag is only functional on the initial boot when seeding the database.")
	flagVersion                 = flag.Bool("version", false, "Show version")
	flagConfigPath              = flag.String("config", "./config.json", "Path to config file")
	flagFilePath                = flag.String("files", "./data", "Path to save application data")
	env                         = flag.Bool("env", false, "Outputs the available environment variables")
	flagRecovery                = flag.Bool("recover", false, "Used for interactive recovery of an account")
	flagConfigOnly              = flag.Bool("config-only", false, "Run interactive installer and save config without installing")
	flagDebug                   = flag.Bool("debug", false, "Force debug logging on db and app logger, ignores db settings on startup")
	flagMigrate                 = flag.String("migrate", "", "Run a named one-off data migration then exit (available: lowercase-recipient-emails)")
	flagDryRun                  = flag.Bool("dry-run", false, "With --migrate or --migrate-sqlite-to-postgres, report what would change without committing any change (the copy leaves the empty schema in the target)")
	flagMigrateSQLiteToPostgres = copycmd.NewSwitchFlag("migrate-sqlite-to-postgres", "Copy the sqlite database of --config into an empty postgres database, then exit. Stop the server first and keep it stopped until the config points at postgres. The target comes from PHISHINGCLUB_DATABASE_DSN or --target-config, never from the command line")
	flagTargetConfig            = flag.String("target-config", "", "With --migrate-sqlite-to-postgres, a config file whose database is the postgres target")
	flagForce                   = copycmd.NewSwitchFlag("force", "With --migrate-sqlite-to-postgres, leave out rows that point at missing rows instead of refusing the copy")
	flagYes                     = copycmd.NewSwitchFlag("yes", "With --migrate-sqlite-to-postgres, do not ask whether the server is stopped, for a run without a terminal")
)

// currentCopyFlags returns the copy flags of the command line
func currentCopyFlags() copycmd.Flags {
	return copycmd.Flags{
		Copy:            flagMigrateSQLiteToPostgres.On(),
		Force:           flagForce.On(),
		Yes:             flagYes.On(),
		TargetConfig:    *flagTargetConfig,
		InvalidSwitches: copycmd.InvalidSwitches(flagMigrateSQLiteToPostgres, flagForce, flagYes),
		Args:            flag.Args(),
		Migrate:         *flagMigrate,
		Recovery:        *flagRecovery,
		Install:         *flagInstall || *flagInstallNonInteractive,
		Uninstall:       *flagUninstall || *flagUninstallNonInteractive,
		Update:          *flagUpdate,
		ConfigOnly:      *flagConfigOnly,
	}
}

func main() {
	flag.Parse()
	if err := copycmd.CheckFlags(currentCopyFlags()); err != nil {
		golog.Fatalf("%s", err)
	}

	if *env {
		cli.OutputEnv()
		return
	}

	if *flagVersion {
		cli.PrintVersion(APP_NAME, version.Get())
		return
	}

	if *flagConfigOnly {
		if err := install.RunInteractiveConfigOnly(*flagConfigPath); err != nil {
			golog.Fatalf("Config generation failed: %s", err)
		}
		return
	}

	if *flagInstall {
		if err := install.Install(); err != nil {
			golog.Fatalf("Installation failed: %s", err)
		}
		return
	}

	if *flagInstallNonInteractive {
		if err := install.InstallNonInteractive(); err != nil {
			golog.Fatalf("Installation failed: %s", err)
		}
		return
	}

	if *flagUninstall {
		if err := install.Uninstall(); err != nil {
			golog.Fatalf("Uninstallation failed: %s", err)
		}
		return
	}

	if *flagUninstallNonInteractive {
		if err := install.UninstallNonInteractive(); err != nil {
			golog.Fatalf("Uninstallation failed: %s", err)
		}
		return
	}

	if *flagUpdate {
		if err := install.Update(); err != nil {
			golog.Fatalf("Update failed: %s", err)
		}
		return
	}

	// the copy reads its own configs, it must not make a default config or
	// apply the environment DSN to the sqlite config
	if flagMigrateSQLiteToPostgres.On() {
		os.Exit(copycmd.Run(copycmd.Options{
			ConfigPath:       *flagConfigPath,
			TargetConfigPath: *flagTargetConfig,
			FilePath:         *flagFilePath,
			DryRun:           *flagDryRun,
			Force:            flagForce.On(),
			Yes:              flagYes.On(),
		}))
	}

	buildMode := app.MODE_DEVELOPMENT
	if build.Flags.Production {
		buildMode = app.MODE_PRODUCTION
	}

	// check if the files path ends with / else add it
	if (*flagFilePath)[len(*flagFilePath)-1:] != "/" {
		*flagFilePath = *flagFilePath + "/"
	}
	acmeCertPath := fmt.Sprintf("%scerts", *flagFilePath)
	ownManagedTLSPath := fmt.Sprintf("%scerts/own-managed", *flagFilePath)
	assetPath := fmt.Sprintf("%sassets", *flagFilePath)
	attachmentsPath := fmt.Sprintf("%sattachments", *flagFilePath)
	brandingPath := fmt.Sprintf("%sbranding", *flagFilePath)

	// print banner and version
	cli.PrintBanner()
	cli.PrintVersion(APP_NAME, version.Get())
	// get conf
	conf, err := app.SetupConfig(
		buildMode,
		*flagConfigPath,
	)
	if err != nil {
		golog.Fatalf("failed to setup config: %s", err)
	}
	// setup database connection
	db, err := app.SetupDatabase(conf)
	if err != nil {
		golog.Fatalf("Failed to connect to database: %s\nDSN: %s", err, conf.Database().DisplayDSN())
	}
	config.ClearDatabaseSecretsFromEnv(conf)
	// on postgres only one instance may use the database, the lock is taken
	// before any migration and held until shutdown
	instanceLock, runMode, err := acquireLockForRun(db, *flagRecovery, *flagMigrate)
	if err != nil {
		golog.Fatalf("Failed to start: %s", err)
	}
	if runMode == lockNextToServer {
		// the running server has migrated the schema, recovery only
		// changes one user and needs no migration or seeding
		_, _ = fmt.Println("The server is running, recovering the account next to it")
		interactiveAccountRecovery(app.NewRepositories(db), app.NewUtils())
		return
	}
	logger, atomicLogger, auditLogger, err := app.SetupLogger(buildMode, conf)
	if err != nil {
		golog.Fatalf("failed to setup logger: %s", err)
	}
	defer func() {
		_ = auditLogger.Sync()
		_ = logger.Sync()
	}()
	// the lock ends with its session, for example when postgres restarts, and
	// a second instance could then start, so losing it stops this process
	instanceLock.Watch(database.InstanceLockCheckInterval, database.StopOnInstanceLockLoss(
		func(err error) {
			logger.Errorw("lost the database instance lock, stopping so that no second instance runs next to this one", "error", err)
			_ = auditLogger.Sync()
			_ = logger.Sync()
		},
		os.Exit,
	))
	if w := conf.Database().TransportWarning(); w != "" {
		logger.Warnw(w, "dsn", conf.Database().DisplayDSN())
	}
	// logged before the stored log level is applied so it is always shown
	if p := conf.AuditLogPath; len(p) > 0 {
		logger.Infow("using audit log file", "path", p)
	}
	// set log levels
	err = setLogLevels(db, atomicLogger, *flagDebug)
	if err != nil {
		// this could fail due to db not being seeded
		db.Logger = db.Logger.LogMode(gormLogger.Silent)
		atomicLogger.SetLevel(zap.InfoLevel)
	}
	loadTimeZone(db, logger)
	// output debug information
	/*
		wd, err := os.Getwd()
		if err != nil {
			logger.Fatalw("Failed to get working directory", "error", err)
		}
		usr, err := user.Current()
		if err != nil {
			logger.Fatalw("Failed to get current user", "error", err)
		}
		// setup configuration
		logger.Debugw("debug",
			"applicationMode", buildMode,
			"working directory", wd,
			"OS user", usr.Username,
			"pathConfig", *flagConfigPath,
		)
	*/
	if p := conf.LogPath; len(p) > 0 {
		logger.Debugw("using log file", "path", p)
	}
	if p := conf.ErrLogPath; len(p) > 0 {
		logger.Debugw("using error log file", "path", p)
	}
	// gin is always set to production mode
	if buildMode == app.MODE_DEVELOPMENT {
		gin.SetMode(gin.ReleaseMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}

	// setup utils and repos
	utils := app.NewUtils()
	repositories := app.NewRepositories(db)
	// run migrations and seeding, including development seeding
	// Use systemd flag to indicate this was installed via systemd
	usingSystemd := *flagInstall || *flagSystemd
	err = seed.InitialInstallAndSeed(db, repositories, logger, usingSystemd)
	if err != nil {
		logger.Fatalw("Failed to run migrations and seeding", "error", err)
	}
	// run a one-off opt in data migration and exit, the schema is guaranteed
	// by the seeding above
	if *flagMigrate != "" {
		switch *flagMigrate {
		case "lowercase-recipient-emails":
			if _, err := seed.LowercaseRecipientEmails(db, logger, *flagDryRun); err != nil {
				logger.Fatalw("migration failed", "migration", *flagMigrate, "error", err)
			}
		default:
			logger.Fatalf("unknown migration: %s", *flagMigrate)
		}
		return
	}
	// setup logging again so it is according to the database
	err = setLogLevels(db, atomicLogger, *flagDebug)
	if err != nil {
		// this could fail due to db not being seeded
		db.Logger = db.Logger.LogMode(gormLogger.Silent)
		atomicLogger.SetLevel(zap.InfoLevel)
	}
	// setup cert magic for TLS cert handling
	certMagicConfig, certMagicCache, err := acme.SetupCertMagic(
		acmeCertPath+"/acme",
		conf,
		db,
		logger,
	)
	if err != nil {
		logger.Errorw("failed to setup certmagic", "error", err)
		return
	}
	// load the country and ASN data into memory. a downloaded package in the
	// data directory wins over the embedded country data.
	ipdata.Init(*flagFilePath, logger)
	// setup services, middleware and controllers
	services := app.NewServices(
		db,
		repositories,
		logger,
		auditLogger,
		utils,
		assetPath,
		attachmentsPath,
		ownManagedTLSPath,
		buildMode,
		certMagicConfig,
		certMagicCache,
		*flagFilePath,
		conf.IPSecurity.ClientIPTrust(),
		conf.RemoteBrowser.ExecPath,
		brandingPath,
		conf.Script.Enabled,
	)
	remotebrowser.SetSandboxWarning(func(msg string) { logger.Warnw(msg) })
	remotebrowser.SetMaxBrowsers(conf.RemoteBrowser.MaxBrowsers)
	// a phishing domain may not take the name the admin server answers on
	services.Domain.AdminHosts = func() []string {
		hosts := []string{conf.TLSHost()}
		if host, _, err := net.SplitHostPort(conf.AdminNetAddress()); err == nil {
			hosts = append(hosts, host)
		}
		return hosts
	}
	// get entra-id options and setup msal client
	ssoOpt, err := services.SSO.GetSSOOptionWithoutAuth(context.Background())
	if err != nil {
		logger.Errorw("failed to setup sso", "error", err)
		return
	}
	if ssoOpt.Enabled {
		switch ssoOpt.Provider() {
		case data.SSOProviderOIDC:
			services.SSO.OIDCClient, err = sso.NewOIDCClient(context.Background(), ssoOpt)
			if err != nil && !errors.Is(err, errs.ErrSSODisabled) {
				// discovery can fail if the provider is unreachable at startup,
				// log and continue so the rest of the server still comes up
				logger.Errorw("failed to setup OIDC client", "error", err)
			}
			// the failure is recoverable, do not let it leak into later checks
			err = nil
		default:
			services.SSO.MSALClient, err = sso.NewEntreIDClient(ssoOpt)
			if err != nil && !errors.Is(err, errs.ErrSSODisabled) {
				logger.Errorw("failed to setup msal client", "error", err)
				return
			}
		}
	}
	middlewares := app.NewMiddlewares(
		1,
		1,
		conf,
		services,
		utils,
		logger,
	)
	controllers := app.NewControllers(
		assetPath,
		attachmentsPath,
		repositories,
		services,
		logger,
		atomicLogger,
		utils,
		db,
		conf,
	)
	// setup admin account
	isInstalled, err := controllers.InitialSetup.IsInstalled(context.Background())
	if err != nil {
		logger.Fatalw("failed to check if app is installed", "error", err)
	}
	if !isInstalled {
		err := controllers.InitialSetup.HandleInitialSetup(context.Background())
		if err != nil {
			logger.Fatalw("failed to handle the installers initial setup", "error", err)
		}
	}
	// TODO run migrations for existing databases

	// interactive account recovery
	if *flagRecovery {
		interactiveAccountRecovery(repositories, utils)
		return
	}
	// setup administration server
	// the recovery of the admin router raises http.ErrAbortHandler again, so a
	// download cut by an error ends as a broken response, see
	// middleware.AbortRecovery
	var adminRouter *gin.Engine
	if !build.Flags.Production {
		adminRouter = gin.New()
		adminRouter.Use(gin.Logger(), gin.CustomRecovery(middleware.AbortRecovery))
	} else {
		adminRouter = gin.New()
		adminRouter.Use(ginzap.GinzapWithConfig(logger.Desugar(), &ginzap.Config{
			TimeFormat: time.RFC3339,
			UTC:        true,
			Context: ginzap.Fn(func(c *gin.Context) []zapcore.Field {
				fields := []zapcore.Field{}
				fields = append(fields, zap.String("host", c.Request.Host))
				fields = append(fields, zap.String("server", "admin"))

				return fields
			}),
		}))
		adminRouter.Use(ginzap.CustomRecoveryWithZap(logger.Desugar(), true, middleware.AbortRecovery))
		logger.Debugw("admin IP security",
			"admin_allowed", strings.Join(conf.IPSecurity.AdminAllowed, ","),
			"trusted_proxies", strings.Join(conf.IPSecurity.TrustedProxies, ","),
			"trusted_ip_header", conf.IPSecurity.TrustedIPHeader,
		)
	}
	// a forwarding header is read only from trusted_proxies, so a client
	// that reaches the admin server directly can not pick its own IP. The same
	// in a development build.
	if err := middleware.UseClientIP(adminRouter, conf.IPSecurity.ClientIPTrust()); err != nil {
		logger.Fatalw("failed to set trusted proxies", "error", err)
	}
	if conf.IPSecurity.TrustedIPHeader == "" && len(conf.IPSecurity.TrustedProxies) > 0 {
		logger.Warnw("ip_security.trusted_proxies is set but ip_security.trusted_ip_header is empty, so common forwarding headers are read. A client can set its own IP with one of them when the proxy does not overwrite it. Set trusted_ip_header to the header the proxy sets")
	}
	if conf.IPSecurity.TrustedIPHeader != "" && len(conf.IPSecurity.TrustedProxies) == 0 {
		logger.Warnw("ip_security.trusted_ip_header is set but ip_security.trusted_proxies is empty, so the header is not read and every request has the address of its connection. Set trusted_proxies to the addresses of the reverse proxy",
			"trusted_ip_header", conf.IPSecurity.TrustedIPHeader,
		)
	}
	adminRouter.Use(middlewares.IPLimiter)
	adminRouter.Use(middleware.SecurityHeaders())

	// read the seeded victim WS path for the remote browser endpoint
	rbWSPath := "rbws" // fallback - real value is seeded at first startup
	if opt, err := repositories.Option.GetByKey(context.Background(), data.OptionKeyRemoteBrowserWSPath); err == nil {
		rbWSPath = opt.Value.String()
	}

	// read the seeded path for the recipient report endpoint
	reportPath := "report" // fallback - real value is seeded at first startup
	if opt, err := repositories.Option.GetByKey(context.Background(), data.OptionKeyReportPath); err == nil {
		reportPath = opt.Value.String()
	}

	adminServer := app.NewAdministrationServer(
		adminRouter,
		controllers,
		middlewares,
		logger,
		certMagicConfig,
		build.Flags.Production,
	)
	adminStartupChannel, adminListener, err := adminServer.StartServer(conf)
	if err != nil {
		logger.Fatalw("Failed to start admin server", "error", err)
	}

	adminStartupResult := <-adminStartupChannel
	if !adminStartupResult.Success && adminStartupResult.Error != nil {
		logger.Fatalw("Failed to start admin server", "error", adminStartupResult.Error)
	}

	// update the config with the actual port if the port was 0
	if conf.AdminNetAddressPort() == 0 {
		err := conf.SetAdminNetAddress(adminListener.Addr().String())
		if err != nil {
			logger.Fatalw("failed to set admin net address", "error", err)
		}
		err = conf.WriteToFile(*flagConfigPath)
		if err != nil {
			logger.Fatalw("failed to write config", "error", err)
		}
	}
	// startup message
	cli.PrintServerStarted("Admin server", adminListener.Addr().String())
	// start the phishing servers (HTTP and HTTPS)
	phishingServer := app.NewServer(
		assetPath,
		ownManagedTLSPath,
		db,
		controllers,
		services,
		repositories,
		logger,
		certMagicConfig,
		rbWSPath,
		reportPath,
		conf.IPSecurity.ClientIPTrust(),
	)

	// the phishing router logs through its own middleware, which leaves out
	// what would tell who made a request, see middleware.PhishingAccessLog.
	// A development build prints every request in full to the console.
	r := gin.New()
	if !build.Flags.Production {
		r.Use(gin.Logger())
	} else {
		r.Use(middleware.PhishingAccessLog(logger.Desugar()))
	}
	// the router reads a forwarding header by the same rule as the rest of the
	// phishing server, only from trusted_proxies
	if err := middleware.ConfigureClientIP(r, conf.IPSecurity.TrustedProxies, conf.IPSecurity.TrustedIPHeader); err != nil {
		logger.Fatalw("failed to set trusted proxies", "error", err)
	}
	r.Use(middleware.PhishingRecovery(logger.Desugar()))
	phishingServer.AssignRoutes(r)
	// the company portal is its own engine. The host dispatch in front of r
	// sends portal login hosts to it before any phishing route runs
	portalEngine, err := app.NewPortalEngine(conf, services, logger, build.Flags.Production)
	if err != nil {
		logger.Fatalw("failed to set up the portal", "error", err)
	}
	portalDispatch := app.NewPortalDispatch(portalEngine, services.PortalAuth.LoadHosts, logger)
	if err := portalDispatch.Reload(context.Background()); err != nil {
		logger.Errorw("failed to load the portal hosts, no portal is served until a load succeeds", "error", err)
	}
	services.PortalHooks.OnChange(portalDispatch.OnChange)
	phishingServer.SetPortalDispatch(portalDispatch)
	// start the HTTP server
	httpTestChan, httpListener, err := phishingServer.StartHTTP(r, conf)
	if err != nil {
		logger.Fatalw("failed to start phishing HTTP server", "error", err)
	}
	httpTestResult := <-httpTestChan
	if !httpTestResult.Success && httpTestResult.Error != nil {
		logger.Fatalw("failed to start phishing HTTP server", "error", httpTestResult.Error)
	}
	cli.PrintServerStarted("Phishing HTTP server", httpListener.Addr().String())
	// start the HTTPSserver
	httpsTestChan, httpsListener, err := phishingServer.StartHTTPS(r, conf)
	if err != nil {
		logger.Fatalw("failed to start HTTPS phishing server", "error", err)
	}
	httpsTestResult := <-httpsTestChan
	if !httpsTestResult.Success && httpsTestResult.Error != nil {
		logger.Fatalw("failed to start HTTPS phishing server", "error", httpsTestResult.Error)
	}
	cli.PrintServerStarted("Phishing HTTPS server", httpsListener.Addr().String())

	// start the task handler
	systemSession, err := model.NewSystemSession()
	if err != nil {
		logger.Fatalw("Failed to load system user", "error", err)
	}
	// the program scheduler runs as the system session, like the send batch
	services.Program.SystemSession = systemSession
	daemon := task.Runner{
		CampaignService:       services.Campaign,
		ProgramService:        services.Program,
		CompanyService:        services.Company,
		RecipientGroupService: services.RecipientGroup,
		UpdateService:         services.Update,
		MicrosoftDeviceCode:   services.MicrosoftDeviceCode,
		OptionService:         services.Option,
		RecipientService:      services.Recipient,
		ScimService:           services.Scim,
		ReportInboxService:    services.ReportInbox,
		PortalAuthService:     services.PortalAuth,
		Logger:                logger,
	}

	// start tasks runner
	// let the system tasks run once before starting the normal work tasks
	// this ensure that a license check is completed before attempting to send out
	// e-mails as that would cancel the e-mail delivery.
	daemonCtx, cancelDaemons := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go daemon.RunSystemTasks(
		daemonCtx,
		systemSession,
		&wg,
	)
	wg.Wait()
	go daemon.Run(
		daemonCtx,
		systemSession,
	)
	go daemon.RunReportInboxes(daemonCtx)
	go portalDispatch.Run(daemonCtx)

	// handle aborts and abort signals

	abort := make(chan struct{})
	abortSignalCh := make(chan os.Signal, 1)
	signal.Notify(abortSignalCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGABRT)

	// listen for abort signals
	go func() {
		sig := <-abortSignalCh
		logger.Warnw("Received abort signal - initiating graceful shutdown",
			"signal", sig,
		)

		// Create context with timeout for shutdown
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		// Graceful shutdown for daemons
		logger.Debugf("Stopping daemons")
		cancelDaemons()

		// Graceful shutdown for admin server
		logger.Debugf("Stopping administration server")
		if err := adminServer.Server.Shutdown(ctx); err != nil {
			logger.Errorw("Admin server shutdown error", "error", err)
		}

		// Graceful shutdown for HTTP server
		logger.Debugf("Stopping HTTP Phishing server")
		if err := phishingServer.HTTPServer.Shutdown(ctx); err != nil {
			logger.Errorw("HTTP server shutdown error", "error", err)
		}

		// Graceful shutdown for HTTPS server
		logger.Debugf("Stopping HTTPS Phishing server")
		if err := phishingServer.HTTPSServer.Shutdown(ctx); err != nil {
			logger.Errorw("HTTPS server shutdown error", "error", err)
		}

		// Drain in flight scripts before closing the database, since their write
		// back funnel needs the DB. Nil when the feature is disabled. Bounded so a
		// full queue cannot overrun the graceful shutdown window: in flight jobs
		// finish, jobs still queued past the window are abandoned (best effort).
		if services.ScriptDispatcher != nil {
			logger.Debugf("Stopping script dispatcher")
			drained := make(chan struct{})
			go func() {
				services.ScriptDispatcher.Stop()
				close(drained)
			}()
			select {
			case <-drained:
			case <-time.After(20 * time.Second):
				logger.Warnw("script dispatcher drain exceeded its window, abandoning queued jobs")
			}
		}

		// let reporting inbox polls finish their writes before the database closes.
		// They stop on the cancelled daemon context, so this is short.
		if services.ReportInbox != nil {
			logger.Debugf("Stopping reporting inbox polls")
			done := make(chan struct{})
			go func() {
				services.ReportInbox.Stop()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				logger.Warnw("reporting inbox polls did not stop in time")
			}
		}

		// Close database connections
		if err := instanceLock.Release(); err != nil {
			logger.Errorw("Error releasing the database instance lock", "error", err)
		}
		sqlDB, err := db.DB()
		if err != nil {
			logger.Errorw("Error getting DB instance", "error", err)
		} else {
			if err := sqlDB.Close(); err != nil {
				logger.Errorw("Error closing database", "error", err)
			}
		}

		logger.Info("Graceful shutdown completed")
		close(abort)
	}()

	logger.Debug("Waiting for abort signal")
	<-abort
}

func interactiveAccountRecovery(repositories *app.Repositories, utils *app.Utilities) {
	// check if we are in the same folder as the binary is in
	ex, err := os.Executable()
	if err != nil {
		_, _ = fmt.Printf("Error getting executable path: %s\n", err)
		return
	}
	binPath := filepath.Dir(ex)
	currentPath, err := os.Getwd()
	if err != nil {
		_, _ = fmt.Printf("Error getting current directory: %s\n", err)
		return
	}
	if binPath != currentPath {
		_, _ = fmt.Printf("Please run this command from the same directory as the binary (%s)\n", binPath)
		return
	}

	// get the username to recover
	var user *model.User
	for user == nil {
		account := ""
		_, _ = fmt.Print("Enter account username: ")
		_, _ = fmt.Scanln(&account)
		username, err := vo.NewUsername(account)
		if err != nil {
			_, _ = fmt.Println("Invalid username")
			continue
		}
		user, err = repositories.User.GetByUsername(
			context.TODO(),
			username,
			&repository.UserOption{},
		)
		if err != nil {
			_, _ = fmt.Printf("Could not find username: %s\n", err)
			continue
		}
		_, _ = fmt.Println("User found")
	}
	uid := user.ID.MustGet()
	for {
		passwordInput := ""
		passwordConfirmInput := ""
		_, _ = fmt.Print("New password: ")
		_, _ = fmt.Scanln(&passwordInput)
		_, _ = fmt.Print("Confirm password: ")
		_, _ = fmt.Scanln(&passwordConfirmInput)
		if passwordInput != passwordConfirmInput {
			_, _ = fmt.Println("Repeated password does not match")
			continue
		}
		newPassword, err := vo.NewReasonableLengthPassword(passwordInput)
		if err != nil {
			_, _ = fmt.Printf("Error in password: %s\n", err)
			continue
		}
		hash, err := utils.PasswordHasher.Hash(newPassword.String())
		if err != nil {
			_, _ = fmt.Printf("Failed to hash password: %s\n", err)
			continue
		}
		err = repositories.User.UpdatePasswordHashByID(
			context.TODO(),
			&uid,
			hash,
		)
		if err != nil {
			_, _ = fmt.Printf("Failed to update password: %s\n", err)
			continue
		}
		_, _ = fmt.Println("Password updated")
		break
	}
	// remove any SSO or TOTP related data
	user.SSOID = nullable.NewNullableWithValue("")
	err = repositories.User.RemoveAllMFA(context.TODO(), &uid)
	if err != nil {
		_, _ = fmt.Println("Failed to remove TOTP and passkeys:", err)
	}
	err = repositories.User.UpdateUserToNoSSO(context.TODO(), &uid)
	if err != nil {
		_, _ = fmt.Println("Failed to remove TOTP:", err)
	}
}

func setLogLevels(db *gorm.DB, atomicLogger *zap.AtomicLevel, forceDebug bool) error {
	// if debug flag is set, force debug logging and ignore db settings
	if forceDebug {
		db.Logger = db.Logger.LogMode(gormLogger.Info)
		atomicLogger.SetLevel(zap.DebugLevel)
		return nil
	}

	// set log levels from DB for logger and db logger
	var dbLogLevel database.Option
	res := db.
		Where("key = ?", data.OptionKeyDBLogLevel).
		First(&dbLogLevel)

	if res.Error != nil && !errors.Is(res.Error, gorm.ErrRecordNotFound) {
		return fmt.Errorf("failed to get DB log level: %w", res.Error)
	}
	switch dbLogLevel.Value {
	case "silent":
		db.Logger = db.Logger.LogMode(gormLogger.Silent)
	case "info":
		db.Logger = db.Logger.LogMode(gormLogger.Info)
	case "warn":
		db.Logger = db.Logger.LogMode(gormLogger.Warn)
	case "error":
		db.Logger = db.Logger.LogMode(gormLogger.Error)
	}
	var logLevel database.Option
	res = db.
		Where("key = ?", data.OptionKeyLogLevel).
		First(&logLevel)
	if res.Error != nil && !errors.Is(res.Error, gorm.ErrRecordNotFound) {
		return fmt.Errorf("failed to get log level: %w", res.Error)
	}
	switch logLevel.Value {
	case "debug":
		atomicLogger.SetLevel(zap.DebugLevel)
	case "info":
		atomicLogger.SetLevel(zap.InfoLevel)
	case "warn":
		atomicLogger.SetLevel(zap.WarnLevel)
	case "error":
		atomicLogger.SetLevel(zap.ErrorLevel)
	}
	return nil
}

// loadTimeZone sets the time zone the server prints dates in from the stored
// option. A missing option or a stored zone that no longer loads leaves the
// server's own zone, so the start never stops on it
func loadTimeZone(db *gorm.DB, logger *zap.SugaredLogger) {
	var timeZone database.Option
	res := db.
		Where("key = ?", data.OptionKeyTimeZone).
		First(&timeZone)
	if res.Error != nil {
		if !errors.Is(res.Error, gorm.ErrRecordNotFound) {
			logger.Warnw("failed to read the time zone, using the server time zone", "error", res.Error)
		}
		return
	}
	if err := service.SetInstallTimeZone(timeZone.Value); err != nil {
		logger.Warnw("stored time zone is unknown, using the server time zone", "timeZone", timeZone.Value)
	}
}

// lockMode is how a run of the binary uses the instance lock
type lockMode int

const (
	// lockHeld: this run holds the lock, it migrates and may run the server
	lockHeld lockMode = iota
	// lockNextToServer: a running server holds the lock, this one shot
	// command runs next to it without migration or seeding
	lockNextToServer
)

// acquireLockForRun takes the instance lock for this run. A running server
// holds it on postgres, so a second server is refused. Account recovery
// changes one user and runs next to the running server, which has already
// migrated the schema. A named migration rewrites data in bulk and needs the
// server stopped first. sqlite has no lock and always gets lockHeld.
func acquireLockForRun(db *gorm.DB, recovery bool, migration string) (*database.InstanceLock, lockMode, error) {
	lock, err := database.AcquireInstanceLock(db)
	if err == nil {
		return lock, lockHeld, nil
	}
	if !errors.Is(err, database.ErrOtherInstanceRunning) {
		return nil, lockHeld, err
	}
	switch {
	case migration != "":
		return nil, lockHeld, fmt.Errorf("--migrate %s rewrites data in bulk, stop the server first: %w", migration, err)
	case recovery:
		return nil, lockNextToServer, nil
	}
	return nil, lockHeld, err
}
