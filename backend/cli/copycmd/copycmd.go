// Package copycmd runs the --migrate-sqlite-to-postgres command: it reads
// the configs, checks the flags, holds the instance lock of the target and
// runs the dbcopy package. main only parses the flags and calls it.
package copycmd

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/phishingclub/phishingclub/app"
	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/dbcopy"
	"github.com/phishingclub/phishingclub/seed"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gorm.io/gorm"
)

// errCopyArgument is returned when the copy gets a positional argument. The
// argument is never shown, it may be a DSN with a password.
var errCopyArgument = errors.New(
	"--migrate-sqlite-to-postgres takes no argument, a DSN on the command line shows in the process list; " +
		"give the target with PHISHINGCLUB_DATABASE_DSN or --target-config",
)

// errCopyFlagAfterArgument is returned when the copy flag, or something that
// looks like a DSN, comes after a positional argument. Go stops reading
// flags at the first argument, so the server would start instead of the
// copy. The arguments are never shown.
var errCopyFlagAfterArgument = errors.New(
	"a flag or a DSN follows an argument on the command line, which is not read as a flag; " +
		"put every flag first, and give the target of --migrate-sqlite-to-postgres with " +
		"PHISHINGCLUB_DATABASE_DSN or --target-config, never on the command line",
)

// copyFlagNames are the flags that only belong to the copy
var copyFlagNames = []string{"migrate-sqlite-to-postgres", "target-config", "force", "yes"}

// SwitchFlag is an on or off command line flag, as flag.Bool, that never
// prints the value it is given: the flag package prints a value it can not
// read as a bool, and an operator may give a DSN with a password by mistake,
// as --migrate-sqlite-to-postgres=postgres://user:password@host/db. Such a
// value turns the flag on and marks it invalid, CheckFlags refuses it
// without showing it.
type SwitchFlag struct {
	name    string
	on      bool
	invalid bool
}

// NewSwitchFlag defines a SwitchFlag on the command line flag set
func NewSwitchFlag(name, usage string) *SwitchFlag {
	f := &SwitchFlag{name: name}
	flag.Var(f, name, usage)
	return f
}

// InvalidSwitches returns the names of the flags given a value that is not
// a bool
func InvalidSwitches(flags ...*SwitchFlag) []string {
	var names []string
	for _, f := range flags {
		if f.Invalid() {
			names = append(names, f.name)
		}
	}
	return names
}

// String returns the value as text
func (f *SwitchFlag) String() string {
	if f != nil && f.on {
		return "true"
	}
	return "false"
}

// Set reads a value given with =, it never returns an error
func (f *SwitchFlag) Set(v string) error {
	b, err := strconv.ParseBool(v)
	if err != nil {
		f.on, f.invalid = true, true
		return nil
	}
	f.on = b
	return nil
}

// IsBoolFlag lets the flag be given without a value
func (f *SwitchFlag) IsBoolFlag() bool { return true }

// On is true when the flag was given
func (f *SwitchFlag) On() bool { return f != nil && f.on }

// Invalid is true when the flag was given a value that is not a bool
func (f *SwitchFlag) Invalid() bool { return f != nil && f.invalid }

// Flags is the part of the command line the copy checks
type Flags struct {
	Copy         bool
	Force        bool
	Yes          bool
	TargetConfig string
	// InvalidSwitches are the names of the switches given a value that is
	// not a bool
	InvalidSwitches []string
	// Args are the positional arguments
	Args       []string
	Migrate    string
	Recovery   bool
	Install    bool
	Uninstall  bool
	Update     bool
	ConfigOnly bool
}

// dsnKeyRegex finds a password anywhere, or a key of a key value DSN at the
// start or after a space. libpq allows spaces around the =, a path with a
// space and no such key is not matched.
var dsnKeyRegex = regexp.MustCompile(
	`password\s*=|(^|\s)(host|hostaddr|port|dbname|user|passfile|sslmode|service)\s*=`,
)

// looksLikeDSN is true for a value that may be a DSN with a password
func looksLikeDSN(v string) bool {
	return strings.Contains(v, "://") ||
		dsnKeyRegex.MatchString(strings.ToLower(v)) ||
		config.LooksLikePostgresDSN(v)
}

// CheckFlags refuses flags that only belong to the copy without it, the
// copy together with another command or an argument, and a value given to
// a switch. No value of the command line is shown in an error.
func CheckFlags(f Flags) error {
	if len(f.InvalidSwitches) > 0 {
		return fmt.Errorf(
			"--%s takes no value (the value is not shown); a DSN on the command line shows in the process list",
			f.InvalidSwitches[0],
		)
	}
	for _, a := range f.Args {
		if looksLikeDSN(a) {
			if f.Copy {
				return errCopyArgument
			}
			return errCopyFlagAfterArgument
		}
		trimmed := strings.TrimLeft(a, "-")
		for _, name := range copyFlagNames {
			if strings.HasPrefix(a, "-") && (trimmed == name || strings.HasPrefix(trimmed, name+"=")) {
				return errCopyFlagAfterArgument
			}
		}
	}
	if !f.Copy {
		if f.Force {
			return errors.New("--force is only used with --migrate-sqlite-to-postgres")
		}
		if f.Yes {
			return errors.New("--yes is only used with --migrate-sqlite-to-postgres")
		}
		if f.TargetConfig != "" {
			return errors.New("--target-config is only used with --migrate-sqlite-to-postgres")
		}
		return nil
	}
	if len(f.Args) > 0 {
		return errCopyArgument
	}
	switch {
	case f.Migrate != "":
		return errors.New("--migrate-sqlite-to-postgres can not be used with --migrate")
	case f.Recovery:
		return errors.New("--migrate-sqlite-to-postgres can not be used with --recover")
	case f.Install:
		return errors.New("--migrate-sqlite-to-postgres can not be used with --install")
	case f.Uninstall:
		return errors.New("--migrate-sqlite-to-postgres can not be used with --uninstall")
	case f.Update:
		return errors.New("--migrate-sqlite-to-postgres can not be used with --update")
	case f.ConfigOnly:
		return errors.New("--migrate-sqlite-to-postgres can not be used with --config-only")
	}
	return nil
}

// copyLockCheckInterval is how often the copy checks its instance lock. The
// check keeps the lock session busy, so an idle limit between this host and
// postgres does not end it, and a lost lock stops the copy at once.
const copyLockCheckInterval = 5 * time.Second

// copyCommand is one run of --migrate-sqlite-to-postgres
type copyCommand struct {
	configPath       string
	targetConfigPath string
	filePath         string
	dryRun           bool
	force            bool
	// yes skips the question whether the server is stopped
	yes bool
	in  io.Reader
	out io.Writer
}

// Options are the command line values the copy uses
type Options struct {
	ConfigPath       string
	TargetConfigPath string
	FilePath         string
	DryRun           bool
	Force            bool
	// Yes answers the question whether the server is stopped, for a run
	// without a terminal
	Yes bool
}

// Run runs the copy of the command line and returns the exit code: 0 when
// the copy was committed, or on a dry run that would commit, 1 otherwise
func Run(opts Options) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cmd := copyCommand{
		configPath:       opts.ConfigPath,
		targetConfigPath: opts.TargetConfigPath,
		filePath:         opts.FilePath,
		dryRun:           opts.DryRun,
		force:            opts.Force,
		yes:              opts.Yes,
		in:               os.Stdin,
		out:              os.Stdout,
	}
	if err := cmd.run(ctx); err != nil {
		if errors.Is(err, dbcopy.ErrCancelled) {
			_, _ = fmt.Fprintf(os.Stderr, "\nThe copy was cancelled, nothing was committed.\n")
			return 1
		}
		// names and messages from the sqlite file can be in the error
		_, _ = fmt.Fprintf(os.Stderr, "\nThe copy failed: %s\n", dbcopy.SafeText(err.Error()))
		return 1
	}
	return 0
}

// errConfigPathDSN is returned for a config path that looks like a DSN. The
// path is not shown, it may hold a password.
var errConfigPathDSN = errors.New(
	"--config and --target-config take the path of a config file, the value looks like a DSN and is not shown; " +
		"a DSN on the command line shows in the process list, give the target with " +
		config.EnvDatabaseDSN + " or in the file of --target-config",
)

// loadConfigDTO reads a config file. A missing file is an error, it is
// never made with defaults as the server start does.
func loadConfigDTO(path string) (*config.ConfigDTO, error) {
	if looksLikeDSN(path) {
		return nil, errConfigPathDSN
	}
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("config file %s can not be read: %w", path, err)
	}
	dir, file := filepath.Split(filepath.Clean(path))
	if dir == "" {
		dir = "."
	}
	dto, err := config.NewDTOFromFile(os.DirFS(dir), file)
	if err != nil {
		return nil, fmt.Errorf("config file %s can not be read: %w", path, err)
	}
	return dto, nil
}

// resolveCopyConfigs returns the sqlite DSN of the source config and the
// config of the postgres target. The source is the --config file, which
// must be the current sqlite config; its DSN is taken from the file only.
// The target is the --target-config file, or the source config with the
// postgres engine, whose DSN comes from PHISHINGCLUB_DATABASE_DSN; both get
// the environment DSN and the password file as the server does. The normal
// config load is not used: it makes a missing file with defaults, and it
// refuses a postgres DSN in the environment next to a sqlite config.
func resolveCopyConfigs(configPath, targetConfigPath string) (string, *config.Config, error) {
	// both paths are checked before any is read, so no error shows one
	if looksLikeDSN(configPath) || looksLikeDSN(targetConfigPath) {
		return "", nil, errConfigPathDSN
	}
	srcDTO, err := loadConfigDTO(configPath)
	if err != nil {
		return "", nil, err
	}
	if srcDTO.Database.Engine != config.DatabaseEngineSQLite {
		return "", nil, fmt.Errorf("--config must be the current sqlite config, %s has the engine %q", configPath, srcDTO.Database.Engine)
	}
	src := config.Database{Engine: config.DatabaseEngineSQLite, DSN: srcDTO.Database.DSN}
	if err := src.Validate(); err != nil {
		return "", nil, fmt.Errorf("the sqlite config %s: %w", configPath, err)
	}
	var targetDTO *config.ConfigDTO
	if targetConfigPath != "" {
		targetDTO, err = loadConfigDTO(targetConfigPath)
		if err != nil {
			return "", nil, err
		}
		if targetDTO.Database.Engine != config.DatabaseEnginePostgres {
			return "", nil, fmt.Errorf("--target-config must have the engine postgres, %s has %q", targetConfigPath, targetDTO.Database.Engine)
		}
	} else {
		d := *srcDTO
		d.Database = config.Database{Engine: config.DatabaseEnginePostgres}
		targetDTO = &d
	}
	target, err := config.FromDTO(targetDTO)
	if errors.Is(err, config.ErrMissingDatabaseDSN) {
		return "", nil, fmt.Errorf("no target database: set %s or use --target-config", config.EnvDatabaseDSN)
	}
	if err != nil {
		// config errors hold no DSN, masked as well to be sure
		return "", nil, config.MaskDSNInError(fmt.Errorf("the target database config: %w", err), os.Getenv(config.EnvDatabaseDSN))
	}
	return src.DSN, target, nil
}

// acquireLockForCopy takes the instance lock of the target. A running server
// holds it, the copy never runs next to one.
func acquireLockForCopy(db *gorm.DB) (*database.InstanceLock, error) {
	lock, err := database.AcquireInstanceLock(db)
	if errors.Is(err, database.ErrOtherInstanceRunning) {
		return nil, fmt.Errorf("a server is using the target database, stop it first: %w", err)
	}
	return lock, err
}

// copyLogger writes the log of the schema build and the startup migration
func copyLogger(out io.Writer) *zap.SugaredLogger {
	enc := zap.NewDevelopmentEncoderConfig()
	core := zapcore.NewCore(zapcore.NewConsoleEncoder(enc), zapcore.AddSync(out), zapcore.InfoLevel)
	return zap.New(core).Sugar()
}

// run runs the copy. Every error it returns has the target DSN masked.
func (c copyCommand) run(ctx context.Context) error {
	srcDSN, targetConf, err := resolveCopyConfigs(c.configPath, c.targetConfigPath)
	if err != nil {
		return err
	}
	targetDSN := targetConf.Database().DSN
	err = c.copy(ctx, srcDSN, targetConf)
	return config.MaskDSNInError(err, targetDSN)
}

// stopServerText is the precondition the copy prints before it starts
const stopServerText = "Stop the server before the copy and keep it stopped until the config points at postgres: " +
	"what the server writes to sqlite after the copy is not in postgres."

// confirmStopped asks the operator whether the server is stopped. Only the
// answer yes goes on. Ctrl+C or SIGTERM while it waits cancels ctx and
// returns dbcopy.ErrCancelled at once.
func (c copyCommand) confirmStopped(ctx context.Context) error {
	if c.yes {
		return nil
	}
	if ctx.Err() != nil {
		return dbcopy.ErrCancelled
	}
	_, _ = fmt.Fprint(c.out, "Is the server stopped, and will it stay stopped until the config points at postgres? Type yes to go on: ")
	type answer struct {
		line string
		err  error
	}
	answered := make(chan answer, 1)
	// a read of the input can not be stopped, on cancel it is left waiting
	// and ends with the process
	go func() {
		line, err := bufio.NewReader(c.in).ReadString('\n')
		answered <- answer{line, err}
	}()
	var a answer
	select {
	case <-ctx.Done():
		return dbcopy.ErrCancelled
	case a = <-answered:
	}
	if ctx.Err() != nil {
		return dbcopy.ErrCancelled
	}
	line, err := a.line, a.err
	if err != nil && strings.TrimSpace(line) == "" {
		return errors.New("no answer on the input, nothing was done; stop the server, then run the copy again, " +
			"with --yes when it runs without a terminal")
	}
	if !strings.EqualFold(strings.TrimSpace(line), "yes") {
		return errors.New("not confirmed, nothing was done")
	}
	return nil
}

// describeSource returns the absolute path of the sqlite file with its size
// and the time it was last written
func describeSource(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%w: %v; check the path in the config, a relative path is read from the working directory",
			dbcopy.ErrSourceDSN, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %s is not a file", dbcopy.ErrSourceDSN, dbcopy.SafeText(path))
	}
	return fmt.Sprintf("%s (%.1f MB, last written %s)", dbcopy.SafeText(path), float64(info.Size())/(1<<20),
		info.ModTime().UTC().Format("2006-01-02 15:04:05 UTC")), nil
}

// copy opens both databases, holds the lock and runs the copy
func (c copyCommand) copy(ctx context.Context, srcDSN string, targetConf *config.Config) error {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(c.out, format+"\n", args...) }
	srcPath, err := dbcopy.SourceFile(srcDSN)
	if err != nil {
		return err
	}
	source, err := describeSource(srcPath)
	if err != nil {
		return err
	}
	p("Copy of the sqlite database into postgres")
	p("%s", stopServerText)
	p("Source: %s, read only", source)
	p("Target: %s", targetConf.Database().DisplayDSN())
	if w := targetConf.Database().TransportWarning(); w != "" {
		p("Warning: %s", w)
	}
	if c.dryRun {
		p("Dry run: no row is committed, the empty schema is made in the target")
	}
	// opened before the source and closed after it, see SourceProbe
	probe, err := dbcopy.OpenSourceProbe(srcPath)
	if err != nil {
		return err
	}
	defer probe.Close()
	if err := probe.Check(); err != nil {
		return err
	}
	if !c.dryRun {
		if err := c.confirmStopped(ctx); err != nil {
			return err
		}
	}
	target, err := database.FromConfig(*targetConf)
	if err != nil {
		return fmt.Errorf("connecting to the target: %w", err)
	}
	config.ClearDatabaseSecretsFromEnv(targetConf)
	if sqlDB, err := target.DB(); err == nil {
		defer sqlDB.Close()
	}
	// held until the startup migration is done
	lock, err := acquireLockForCopy(target)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()
	// a lost lock stops the copy at once, the check also keeps the lock
	// session from being idle
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	lock.Watch(copyLockCheckInterval, func(err error) {
		cancel(fmt.Errorf("%w: %v", dbcopy.ErrLockLost, err))
	})
	src, err := dbcopy.OpenSource(srcDSN)
	if err != nil {
		return err
	}
	if sqlDB, err := src.DB(); err == nil {
		defer sqlDB.Close()
	}
	logger := copyLogger(c.out)
	filePath := c.filePath
	if filePath != "" && filePath[len(filePath)-1] != '/' {
		filePath += "/"
	}
	report, err := dbcopy.Run(ctx, dbcopy.Options{
		Source:      src,
		Target:      target,
		Lock:        lock,
		DryRun:      c.dryRun,
		Force:       c.force,
		Out:         c.out,
		Logger:      logger,
		SourceInUse: probe.Check,
		FilePath:    filePath,
		AssetPath:   filePath + "assets",
	})
	if report != nil {
		report.Print(c.out)
	}
	if err != nil {
		return err
	}
	if !report.Committed {
		return nil
	}
	p("Updating the planner statistics (ANALYZE)")
	if err := target.WithContext(ctx).Exec("ANALYZE").Error; err != nil {
		return fmt.Errorf("the rows are copied and committed, ANALYZE failed (start the server, it works without): %w", err)
	}
	p("Running the startup migration")
	if err := seed.StartupMigration(target.WithContext(ctx), app.NewRepositories(target), logger); err != nil {
		return fmt.Errorf("the rows are copied and committed, the startup migration failed; start the server, it runs it again: %w", err)
	}
	c.printNextSteps(source)
	return nil
}

// printNextSteps tells the operator how to switch the server to postgres
func (c copyCommand) printNextSteps(source string) {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(c.out, format+"\n", args...) }
	p("")
	p("Next steps:")
	p("  1. Keep the server stopped until the config points at postgres.")
	p("  2. In %s set \"engine\" to \"postgres\" and \"dsn\" to the target DSN.", dbcopy.SafeText(c.configPath))
	p("     Keep the password out of the file with \"password_file\" or %s.", config.EnvDatabasePasswordFile)
	p("  3. Keep the data directory %s as it is: assets, attachments, certificates and branding are files and stay there.",
		dbcopy.SafeText(c.filePath))
	p("  4. Start the service. Everyone signs in again, sessions are not copied.")
	p("  5. Keep the sqlite database %s: the copy did not change it, it is the way back.", source)
}
