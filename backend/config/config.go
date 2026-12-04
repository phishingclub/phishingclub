package config

import (
	"encoding/json"
	"fmt"
	"io/fs"
	golog "log"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/go-errors/errors"

	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/file"
	"github.com/phishingclub/phishingclub/utils"
)

var (
	ErrMissingIP          = errors.New("missing IP")
	ErrMissingPort        = errors.New("missing port")
	ErrMissingDatabaseDSN = errors.New("missing database DSN")
	ErrInvalidIP          = errors.New("invalid IP")
	ErrInvalidPort        = errors.New("invalid port")
	ErrInvalidDatabase    = errors.New("invalid database")
	ErrWriterIsNil        = errors.New("writer is nil")
)

const (
	DefaultACMEEmail    = ""
	DefaultDevACMEEmail = ""

	DefaultAdministrationUseSqlite = "sqlite3"
	DefaultDatabase                = DefaultAdministrationUseSqlite
	DefaultAdministrationDSN       = "file:./db.sqlite3"

	DefaultDevAdministrationPort = 0 // 0 uses ephemeral port, random available port
	DefaultDevHTTPPhishingPort   = 8080
	DefaultDevHTTPSPhishingPort  = 8443

	DefaultProductionAdministrationPort = 0 // 0 uses ephemeral port, random available port
	DefaultProductionHTTPPhishingPort   = 80
	DefaultProductionHTTPSPhishingPort  = 443

	// empty is none
	DefaultLogFilePath    = ""
	DefaultErrLogFilePath = ""

	DefaultTrustedIPHeader = ""

	DefaultAdminHost          = ""
	DefaultAdminAutoTLS       = true
	DefaultAdminAutoTLSString = "true"
)

var (
	defaultTrustedProxies = []string{}
	defaultAdminAllowed   = []string{}
)

type (
	// Config config
	Config struct {
		acme ACME

		tlsHost string
		tlsAuto bool

		tlsCertPath string
		tlsKeyPath  string

		adminNetAddress         net.TCPAddr
		phishingHTTPNetAddress  net.TCPAddr
		phishingHTTPSNetAddress net.TCPAddr
		database                Database
		// databaseDSNOverride is the DSN from the environment and or with
		// the password from the password file, it is used instead of
		// database.DSN and is not written to the config file
		databaseDSNOverride string
		fileWriter          file.Writer

		LogPath    string
		ErrLogPath string
		// AuditLogPath is an optional extra file for audit events. Audit events
		// are always written to the normal log output as well.
		AuditLogPath string

		IPSecurity     IPSecurityConfig
		RemoteBrowser  RemoteBrowserServerConfig
		Script         ScriptServerConfig
		Authentication AuthenticationConfig
	}

	// ConfigDTO config DTO
	ConfigDTO struct {
		ACME                 ACME                      `json:"acme"`
		AdministrationServer AdministrationServer      `json:"administration"`
		PhishingServer       PhishingServer            `json:"phishing"`
		Database             Database                  `json:"database"`
		Log                  Log                       `json:"log"`
		IPSecurity           IPSecurityConfig          `json:"ip_security"`
		RemoteBrowser        RemoteBrowserServerConfig `json:"remote_browser"`
		Script               ScriptServerConfig        `json:"script"`
		Authentication       AuthenticationConfig      `json:"authentication"`
	}

	// AuthenticationConfig holds server level authentication settings.
	AuthenticationConfig struct {
		// LocalLoginBreakglass keeps username and password login available even
		// when exclusive SSO is enabled. Set at the server level only as a
		// recovery path if the identity provider is misconfigured and locks
		// everyone out. Defaults to false.
		LocalLoginBreakglass bool `json:"local_login_breakglass"`
	}

	Log struct {
		Path      string `json:"path"`
		ErrorPath string `json:"errorPath"`
		AuditPath string `json:"auditPath"`
	}

	// AdministrationServer ConfigDTO administration
	AdministrationServer struct {
		TLSHost     string `json:"tls_host"`
		TLSAuto     bool   `json:"tls_auto"`
		TLSCertPath string `json:"tls_cert_path"`
		TLSKeyPath  string `json:"tls_key_path"`
		Address     string `json:"address"`
	}

	// PhishingServer ConfigDTO phishing
	PhishingServer struct {
		Http  string `json:"http"`
		Https string `json:"https"`
	}

	// Database is the database part of the config file.
	// engine is sqlite3 or postgres. The pool settings apply to postgres only,
	// unset or 0 uses the default: max_open_conns 25, max_idle_conns 25,
	// conn_max_lifetime "30m" (a Go duration, "0s" is no limit). sqlite
	// always uses a fixed pool of 8. With postgres the PHISHINGCLUB_DATABASE_DSN
	// environment variable replaces dsn when set and is never written back
	// to the file. With sqlite it is ignored, a postgres DSN there or in dsn
	// is refused. password_file names a file that holds only the postgres
	// password, which is then added to the DSN in memory, so the config file
	// and the environment do not hold it. PHISHINGCLUB_DATABASE_PASSWORD_FILE
	// replaces password_file when set.
	Database struct {
		Engine          string `json:"engine"`
		DSN             string `json:"dsn"`
		PasswordFile    string `json:"password_file,omitempty"`
		MaxOpenConns    int    `json:"max_open_conns,omitempty"`
		MaxIdleConns    int    `json:"max_idle_conns,omitempty"`
		ConnMaxLifetime string `json:"conn_max_lifetime,omitempty"`
	}

	// ACME ConfigDTO acme
	ACME struct {
		Email string `json:"email"`
	}

	// RemoteBrowserServerConfig holds server-side remote browser settings.
	RemoteBrowserServerConfig struct {
		// Enabled controls whether the remote browser feature is available.
		// Defaults to false. When false all remote browser endpoints return 404.
		// When true all built-in safeguards are removed (Chrome flag blocklist,
		// URL scheme restriction) because operators are trusted at server level.
		// Only enable on instances where every operator is trusted as a server admin.
		Enabled bool `json:"enabled"`
		// ExecPath is the path to a Chrome/Chromium binary. When empty an
		// installed Chrome or Chromium is used, and without one Chromium is
		// downloaded on first use. Set at the server level only.
		ExecPath string `json:"exec_path"`
		// MaxBrowsers is how many browsers of remote browser sessions run at
		// the same time. Zero uses the default of 50.
		MaxBrowsers int `json:"max_browsers,omitempty"`
	}

	// ScriptServerConfig holds server side script settings.
	ScriptServerConfig struct {
		// Enabled controls whether the script feature is available.
		// Defaults to false. When false all script endpoints return 404 and
		// no scripts run. When true admin authored scripts run in a sandboxed
		// engine with outbound network access, so only enable on instances where
		// every operator is trusted as a server admin.
		Enabled bool `json:"enabled"`
	}
)

type IPSecurityConfig struct {
	// ip/cidr that are allowed to access the admin interface
	AdminAllowed []string `json:"admin_allowed"`

	// ip/cidr of legitimate reverse proxies (e.g., Nginx, HAProxy, Cloudflare edges)
	TrustedProxies []string `json:"trusted_proxies"`

	// the one header a trusted proxy sets with the real client IP. When set,
	// only this header is read and only from trusted_proxies. When empty the
	// phishing server checks a fixed list of common headers.
	// examples: CF-Connecting-IP, X-Real-IP, True-Client-IP, X-Forwarded-For
	TrustedIPHeader string `json:"trusted_ip_header"`
}

// ClientIPTrust returns the proxy trust used to read the client IP on the
// phishing server
func (c IPSecurityConfig) ClientIPTrust() utils.IPTrust {
	return utils.IPTrust{
		Proxies: c.TrustedProxies,
		Header:  c.TrustedIPHeader,
	}
}

// ValidateFileWriter validates the file writer
func ValidateFileWriter(fileWriter file.Writer) error {
	if fileWriter == nil {
		return ErrWriterIsNil
	}
	return nil
}

// NewConfig factory
func NewConfig(
	acmeEmail string,
	tlsHost string,
	tlsAuto bool,
	adminPublicCertPath string,
	adminPrivateCertKey string,
	adminAddress string,
	phishingHTTPAddress string,
	phishingHTTPSAddress string,
	database Database,
	fileWriter file.Writer,
	logPath string,
	errLogPath string,
	ipSecurity IPSecurityConfig,
) (*Config, error) {
	return newConfig(
		acmeEmail, tlsHost, tlsAuto, adminPublicCertPath, adminPrivateCertKey,
		adminAddress, phishingHTTPAddress, phishingHTTPSAddress, database,
		fileWriter, logPath, errLogPath, ipSecurity, readDatabasePasswordFile,
	)
}

// PasswordFileReader returns the database password held in the file at path
type PasswordFileReader func(path string) (string, error)

// newConfig is NewConfig with the reader of the database password file
func newConfig(
	acmeEmail string,
	tlsHost string,
	tlsAuto bool,
	adminPublicCertPath string,
	adminPrivateCertKey string,
	adminAddress string,
	phishingHTTPAddress string,
	phishingHTTPSAddress string,
	database Database,
	fileWriter file.Writer,
	logPath string,
	errLogPath string,
	ipSecurity IPSecurityConfig,
	readPasswordFile PasswordFileReader,
) (*Config, error) {
	if err := ValidateFileWriter(fileWriter); err != nil {
		return nil, errs.Wrap(err)
	}
	adminNetAddress, err := StringAddressToTCPAddr(adminAddress)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	phishingHTTPNetAddress, err := StringAddressToTCPAddr(phishingHTTPAddress)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	phishingHTTPSNetAddress, err := StringAddressToTCPAddr(phishingHTTPSAddress)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	// the DSN from the environment applies to postgres only. With sqlite a
	// postgres DSN there is refused, so the server does not start on a new
	// empty sqlite database while the operator expects postgres.
	dsnOverride := ""
	effective := database
	if env := databaseDSNFromEnv(); env != "" {
		switch database.Engine {
		case DatabaseEnginePostgres:
			dsnOverride = env
			effective.DSN = env
		case DatabaseEngineSQLite:
			if LooksLikePostgresDSN(env) {
				return nil, fmt.Errorf("%w (from %s)", ErrDatabaseEngineMismatch, EnvDatabaseDSN)
			}
		}
	}
	if effective.Engine == DatabaseEnginePostgres {
		passwordFile := effective.PasswordFile
		if env := os.Getenv(EnvDatabasePasswordFile); env != "" {
			passwordFile = env
		}
		if passwordFile != "" {
			if strings.TrimSpace(effective.DSN) == "" {
				return nil, ErrMissingDatabaseDSN
			}
			password, err := readPasswordFile(passwordFile)
			if err != nil {
				return nil, err
			}
			withPassword, err := DSNWithPassword(effective.DSN, password)
			if err != nil {
				return nil, err
			}
			dsnOverride = withPassword
			effective.DSN = withPassword
		}
	}
	if err := effective.validate(); err != nil {
		return nil, err
	}

	return &Config{
		acme: ACME{
			Email: acmeEmail,
		},
		tlsHost:                 tlsHost,
		tlsAuto:                 tlsAuto,
		tlsCertPath:             adminPublicCertPath,
		tlsKeyPath:              adminPrivateCertKey,
		adminNetAddress:         *adminNetAddress,
		phishingHTTPNetAddress:  *phishingHTTPNetAddress,
		phishingHTTPSNetAddress: *phishingHTTPSNetAddress,
		database:                database,
		databaseDSNOverride:     dsnOverride,
		fileWriter:              &file.FileWriter{},
		LogPath:                 logPath,
		ErrLogPath:              errLogPath,
		IPSecurity:              ipSecurity,
	}, nil
}

// NewDevDefaultConfig returns a default config
func NewDevDefaultConfig() *Config {
	tlsHost := "phish.test"
	tlsAuto := false
	publicCertPath := fmt.Sprintf(
		"%s/%s",
		data.DefaultAdminCertDir,
		data.DefaultAdminPublicCertFileName,
	)
	privateCertPath := fmt.Sprintf(
		"%s/%s",
		data.DefaultAdminCertDir,
		data.DefaultAdminPrivateCertFileName,
	)
	return &Config{
		acme: ACME{
			Email: DefaultACMEEmail,
		},
		tlsHost:     tlsHost,
		tlsAuto:     tlsAuto,
		tlsCertPath: publicCertPath,
		tlsKeyPath:  privateCertPath,
		adminNetAddress: net.TCPAddr{
			IP:   net.IPv4(0, 0, 0, 0),
			Port: DefaultDevAdministrationPort,
		},
		phishingHTTPNetAddress: net.TCPAddr{
			IP:   net.IPv4(0, 0, 0, 0),
			Port: DefaultDevHTTPPhishingPort,
		},
		phishingHTTPSNetAddress: net.TCPAddr{
			IP:   net.IPv4(0, 0, 0, 0),
			Port: DefaultDevHTTPSPhishingPort,
		},
		database: Database{
			Engine: DefaultAdministrationUseSqlite,
			DSN:    DefaultAdministrationDSN,
		},
		fileWriter: &file.FileWriter{},
		LogPath:    DefaultLogFilePath,
		ErrLogPath: DefaultErrLogFilePath,
		IPSecurity: IPSecurityConfig{
			AdminAllowed:    []string{},
			TrustedProxies:  []string{},
			TrustedIPHeader: "",
		},
	}
}

// NewDevDefaultConfig returns a default config
func NewProductionDefaultConfig() *Config {
	tlsHost := "localhost"
	tlsAuto := DefaultAdminAutoTLS
	publicCertPath := fmt.Sprintf(
		"%s/%s",
		data.DefaultAdminCertDir,
		data.DefaultAdminPublicCertFileName,
	)
	privateCertPath := fmt.Sprintf(
		"%s/%s",
		data.DefaultAdminCertDir,
		data.DefaultAdminPrivateCertFileName,
	)
	return &Config{
		acme: ACME{
			Email: DefaultACMEEmail,
		},
		tlsHost:     tlsHost,
		tlsAuto:     tlsAuto,
		tlsCertPath: publicCertPath,
		tlsKeyPath:  privateCertPath,
		adminNetAddress: net.TCPAddr{
			IP:   net.IPv4(0, 0, 0, 0),
			Port: DefaultProductionAdministrationPort,
		},
		phishingHTTPNetAddress: net.TCPAddr{
			IP:   net.IPv4(0, 0, 0, 0),
			Port: DefaultProductionHTTPPhishingPort,
		},
		phishingHTTPSNetAddress: net.TCPAddr{
			IP:   net.IPv4(0, 0, 0, 0),
			Port: DefaultProductionHTTPSPhishingPort,
		},

		database: Database{
			Engine: DefaultAdministrationUseSqlite,
			DSN:    DefaultAdministrationDSN,
		},
		fileWriter: &file.FileWriter{},
		IPSecurity: IPSecurityConfig{
			AdminAllowed:    []string{},
			TrustedProxies:  []string{},
			TrustedIPHeader: "",
		},
	}
}

// ACMEEmail returns the acme email
func (c *Config) ACMEEmail() string {
	return c.acme.Email
}

// SetACMEEmail sets the acme email
func (c *Config) SetACMEEmail(email string) {
	c.acme.Email = email
}

// TLSHost returns the host to use for admin server
func (c *Config) TLSHost() string {
	return c.tlsHost
}

// TLSAuto returns if ACME service should handle TLS for the admin server
func (c *Config) TLSAuto() bool {
	return c.tlsAuto
}

// TLSCertPath returns the cert path
func (c *Config) TLSCertPath() string {
	return c.tlsCertPath
}

// TLSKeyPath returns the private key
func (c *Config) TLSKeyPath() string {
	return c.tlsKeyPath
}

// SetTLSHost sets the admin host
func (c *Config) SetTLSHost(host string) {
	c.tlsHost = host
}

// SetTLSCertPath sets the TLS certificate path
func (c *Config) SetTLSCertPath(certPath string) {
	c.tlsCertPath = certPath
}

// SetTLSKeyPath sets the TLS private key path
func (c *Config) SetTLSKeyPath(keyPath string) {
	c.tlsKeyPath = keyPath
}

// SetTLSAuto sets if a ACME service should handle TLS for the admin server
func (c *Config) SetTLSAuto(auto bool) {
	c.tlsAuto = auto
}

// SetAdminNetAddress sets the administration network address
func (c *Config) SetAdminNetAddress(adminNetAddress string) error {
	newAddr, err := StringAddressToTCPAddr(adminNetAddress)
	if err != nil {
		return err
	}
	c.adminNetAddress = *newAddr
	return nil
}

// SetPhishingHTTPNetAddress sets the phishing network address
func (c *Config) SetPhishingHTTPNetAddress(addr string) error {
	newAddr, err := StringAddressToTCPAddr(addr)
	if err != nil {
		return err
	}
	c.phishingHTTPNetAddress = *newAddr
	return nil
}

// SetPhishingHTTPNetAddress sets the phishing network address
func (c *Config) SetPhishingHTTPSNetAddress(addr string) error {
	newAddr, err := StringAddressToTCPAddr(addr)
	if err != nil {
		return err
	}
	c.phishingHTTPSNetAddress = *newAddr
	return nil
}

// SetDatabaseEngine sets the database engine
func (c *Config) SetDatabaseEngine(engine string) {
	c.database.Engine = engine
}

// SetDatabaseDSN sets the database DSN
func (c *Config) SetDatabaseDSN(dsn string) {
	c.database.DSN = dsn
}

// SetLogPath sets the log file path
func (c *Config) SetLogPath(path string) {
	c.LogPath = path
}

// SetErrLogPath sets the error log file path
func (c *Config) SetErrLogPath(path string) {
	c.ErrLogPath = path
}

// SetRemoteBrowserEnabled enables or disables the remote browser feature.
func (c *Config) SetRemoteBrowserEnabled(enabled bool) {
	c.RemoteBrowser.Enabled = enabled
}

// SetRemoteBrowserExecPath sets the Chrome binary path used by the remote browser runner.
func (c *Config) SetRemoteBrowserExecPath(path string) {
	c.RemoteBrowser.ExecPath = path
}

// SetFileWriter sets the file writer
func (c *Config) SetFileWriter(fileWriter file.Writer) error {
	if err := ValidateFileWriter(fileWriter); err != nil {
		return fmt.Errorf("failed to set file writer on config: %w", err)
	}
	c.fileWriter = fileWriter
	return nil
}

// Write writes the config to a writer
func (c *Config) WriteToFile(filepath string) error {
	dto := c.ToDTO()
	conf, err := json.MarshalIndent(dto, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}

	if _, ok := c.fileWriter.(*file.FileWriter); ok {
		return writeConfigFile(filepath, conf)
	}
	if _, err := c.fileWriter.Write(filepath, conf, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600); err != nil {
		return fmt.Errorf("failed to write config: %w", err)
	}

	return nil
}

// writeConfigFile writes the config file. It can hold a database password,
// so only the owner may read it. The file is opened without following a
// symlink, as the folder can be owned by the service user and the installer
// writes as root. A FIFO in place of the file does not block the open and
// is refused. Its mode is set on the open file before the old content is
// replaced, an existing file keeps its mode on open. The file is written in
// place and not renamed over, as docker often mounts it as a single file. A
// file owned by another user can not be changed, which is warned about.
func writeConfigFile(path string, content []byte) error {
	// #nosec G304 the path of the config file the operator gave
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return fmt.Errorf("failed to write config: %s is a symlink, refusing to write through it", path)
		}
		return fmt.Errorf("failed to write config: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("failed to write config: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("failed to write config: %s is not a regular file", path)
	}
	if err := f.Chmod(0600); err != nil {
		if !errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("failed to set config file permissions: %w", err)
		}
		golog.Printf("warning: can not set the mode of config file %s to 0600, other users may be able to read it", path)
	}
	if err := f.Truncate(0); err != nil {
		return fmt.Errorf("failed to write config: %w", err)
	}
	if _, err := f.Write(content); err != nil {
		return fmt.Errorf("failed to write config: %w", err)
	}
	return nil
}

// StringAddressToTCPAddr converts a string address to a TCPAddr
func StringAddressToTCPAddr(address string) (*net.TCPAddr, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil, ErrInvalidIP
	}
	// convert port to int
	p, err := strconv.Atoi(port)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if p < 0 || p > 65535 {
		return nil, ErrInvalidPort
	}
	return &net.TCPAddr{
		IP:   ip,
		Port: p,
	}, nil
}

// FromDTO creates a *Config from a DTO
func FromDTO(dto *ConfigDTO) (*Config, error) {
	return FromDTOWithPasswordReader(dto, readDatabasePasswordFile)
}

// FromDTOWithPasswordReader is FromDTO with the reader of the database
// password file. The installer passes a reader that only opens the file it
// checked.
func FromDTOWithPasswordReader(dto *ConfigDTO, readPasswordFile PasswordFileReader) (*Config, error) {
	cfg, err := newConfig(
		dto.ACME.Email,
		dto.AdministrationServer.TLSHost,
		dto.AdministrationServer.TLSAuto,
		dto.AdministrationServer.TLSCertPath,
		dto.AdministrationServer.TLSKeyPath,
		dto.AdministrationServer.Address,
		dto.PhishingServer.Http,
		dto.PhishingServer.Https,
		dto.Database,
		file.FileWriter{},
		dto.Log.Path,
		dto.Log.ErrorPath,
		dto.IPSecurity,
		readPasswordFile,
	)
	if err != nil {
		return nil, err
	}
	cfg.RemoteBrowser = dto.RemoteBrowser
	cfg.Script = dto.Script
	cfg.Authentication = dto.Authentication
	cfg.AuditLogPath = dto.Log.AuditPath
	return cfg, nil
}

// ToDTO converts a *Config to a *ConfigDTO
func (c *Config) ToDTO() *ConfigDTO {
	return &ConfigDTO{
		ACME: ACME{
			Email: c.acme.Email,
		},
		AdministrationServer: AdministrationServer{
			TLSHost:     c.TLSHost(),
			TLSAuto:     c.TLSAuto(),
			TLSCertPath: c.TLSCertPath(),
			TLSKeyPath:  c.TLSKeyPath(),
			Address:     c.AdminNetAddress(),
		},
		PhishingServer: PhishingServer{
			Http:  c.phishingHTTPNetAddress.String(),
			Https: c.phishingHTTPSNetAddress.String(),
		},
		// the file values, the DSN from the environment is never written
		Database: c.database,
		Log: Log{
			Path:      c.LogPath,
			ErrorPath: c.ErrLogPath,
			AuditPath: c.AuditLogPath,
		},
		IPSecurity:     c.IPSecurity,
		RemoteBrowser:  c.RemoteBrowser,
		Script:         c.Script,
		Authentication: c.Authentication,
	}
}

// AdminNetAddress returns the administration network address
func (c *Config) AdminNetAddress() string {
	return c.adminNetAddress.String()
}

// AdminNetAddressPort returns the administration network address port
func (c *Config) AdminNetAddressPort() int {
	return c.adminNetAddress.Port
}

// PhishingHTTPNetAddress returns the phishing network address
func (c *Config) PhishingHTTPNetAddress() string {
	return c.phishingHTTPNetAddress.String()
}

// PhishingHTTPNetAddressPort returns the phishing network address port
func (c *Config) PhishingHTTPNetAddressPort() int {
	return c.phishingHTTPNetAddress.Port
}

// PhishingHTTPSNetAddress returns the phishing network address
func (c *Config) PhishingHTTPSNetAddress() string {
	return c.phishingHTTPSNetAddress.String()
}

// PhishingHTTPSNetAddressPort returns the phishing network address port
func (c *Config) PhishingHTTPSNetAddressPort() int {
	return c.phishingHTTPSNetAddress.Port
}

// Database returns the database settings in use, the DSN from the
// environment replaces the one from the file when set
func (c *Config) Database() Database {
	d := c.database
	if c.databaseDSNOverride != "" {
		d.DSN = c.databaseDSNOverride
	}
	return d
}

// NewDTOFromFile creates a *ConfigDTO from a file
func NewDTOFromFile(filesystem fs.FS, path string) (*ConfigDTO, error) {
	var conf ConfigDTO
	f, err := filesystem.Open(path)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	dec := json.NewDecoder(f)
	err = dec.Decode(&conf)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return &conf, nil
}
