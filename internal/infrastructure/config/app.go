package config

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/pkg/blnk"
	"github.com/LoopRail/nora/pkg/vault"
	"github.com/emperorsixpacks/yamlx"
)

type AppConfig struct {
	Env           EnvConfig           `yaml:"env,required"`
	Storage       StorageConfig       `yaml:"storage,required"`
	Server        ServerConfig        `yaml:"server,required"`
	Chain         TokensConfig        `yaml:"chain,required"`
	Indexer       IndexerConfig       `yaml:"indexer,required"`
	Wallet        WalletConfig        `yaml:"wallet,omitempty"`
	Ledger        LedgerConfig        `yaml:"ledger,omitempty"`
	Observability ObservabilityConfig `yaml:"observability,omitempty"`
}

// LedgerConfig connects nora to its internal Blnk ledger. The connection
// settings are blnk.Config's (enabled, host, api_key, timeout_seconds); api_key
// may be a `vault:path#field` reference so the key stays out of the config.
type LedgerConfig struct {
	blnk.Config `yaml:",inline"`

	// CustomerLedgerID is the id of the ledger customer wallet balances live in.
	CustomerLedgerID string `yaml:"customer_ledger_id,omitempty"`

	// DepositSource is where deposits are credited from: a balance id or @indicator.
	// Empty means Blnk's "@world", money from outside the books.
	DepositSource string `yaml:"deposit_source,omitempty"`
}

// WalletConfig says where the wallet secrets live. Nothing here is a secret:
// the values are locations inside the configured Vault.
type WalletConfig struct {
	Master MasterWalletConfig `yaml:"master,omitempty"`
}

// MasterWalletConfig locates the master wallet's secret in Vault.
//
// The secret at SecretPath (relative to storage.vault.mount_path) is read once
// and must hold the pool wallet's private key in PrivateKeyField. If
// MnemonicField is set, an HD mnemonic is loaded from the same secret too.
type MasterWalletConfig struct {
	SecretPath      string `yaml:"secret_path,omitempty"`
	PrivateKeyField string `yaml:"private_key_field,omitempty"` // default "private_key"
	MnemonicField   string `yaml:"mnemonic_field,omitempty"`    // optional
}

// Configured reports whether a master wallet secret has been named.
func (m MasterWalletConfig) Configured() bool { return m.SecretPath != "" }

type ObservabilityConfig struct {
	Sentry  SentryConfig  `yaml:"sentry,omitempty"`
	Grafana GrafanaConfig `yaml:"grafana,omitempty"`
	Loki    LokiConfig    `yaml:"loki,omitempty"`
}

type EnvConfig struct {
	Environment string `yaml:"environment,required,enum=dev|staging|prod"`
	Network     string `yaml:"network,required,enum=testnet|mainnet"`
	EnvFile     string `yaml:"env_file,omitempty"`
}

type IndexerConfig struct {
	HealthAddr string `yaml:"health_addr,required"`
	LogLevel   string `yaml:"log_level,required,enum=debug|info|warn|error"`
	LogJSON    bool   `yaml:"log_json"`
	// StoreTransfers makes the indexer record every transfer in Postgres and watch the
	// wallets stored there. Turn it on wherever deposits matter (staging, production):
	// with it on, the indexer refuses to start if the database is unreachable or behind,
	// rather than run and skip storing deposits. Off, transfers are only logged.
	StoreTransfers bool `yaml:"store_transfers"`
}

type SentryConfig struct {
	DSN              string  `yaml:"dsn,omitempty"`
	Environment      string  `yaml:"environment,omitempty"`
	TracesSampleRate float64 `yaml:"traces_sample_rate,omitempty"`
	Enabled          bool    `yaml:"enabled,omitempty"`
}

type GrafanaConfig struct {
	URL     string `yaml:"url,omitempty"`
	APIKey  string `yaml:"api_key,omitempty"`
	Enabled bool   `yaml:"enabled,omitempty"`
}

type LokiConfig struct {
	URL     string `yaml:"url,omitempty"`
	Enabled bool   `yaml:"enabled,omitempty"`
}

type ServerConfig struct {
	Port int    `yaml:"port,required"`
	Host string `yaml:"host,required"`
}

type StorageConfig struct {
	Redis    RedisConfig    `yaml:"redis,required"`
	Database DatabaseConfig `yaml:"database,required"`
	Vault    vault.Config   `yaml:"vault,omitempty"`
}

type RedisConfig struct {
	Addr         string `yaml:"redis_addr,omitempty"`
	Port         int    `yaml:"redis_port,omitempty"`
	Host         string `yaml:"redis_host,omitempty"`
	ExternalAddr string `yaml:"redis_external_addr,omitempty"`
	Username     string `yaml:"redis_username,omitempty"`
	Password     string `yaml:"redis_password,omitempty"`
}

type DatabaseConfig struct {
	DB           string `yaml:"database_db,omitempty,enum=postgres"` // only Postgres is supported
	Host         string `yaml:"database_host,omitempty"`
	Port         int    `yaml:"database_port,omitempty"`
	ExternalAddr string `yaml:"database_external_addr,omitempty"`
	Name         string `yaml:"database_name,omitempty"`
	User         string `yaml:"database_user,omitempty"`
	Password     string `yaml:"database_password,omitempty"`
	DatabaseURL  string `yaml:"database_url,omitempty"`
	// SSLMode is the libpq sslmode: disable, allow, prefer, require, verify-ca or
	// verify-full. Defaults to "disable" (local development); use require or stronger
	// anywhere the database is not on a private network.
	SSLMode string `yaml:"database_sslmode,omitempty"`
}

func (rc *RedisConfig) Validate() error {
	return validate([]string{"redis_addr", "redis_host", "redis_port", "redis_password"}, rc)
}

func (dc *DatabaseConfig) Validate() error {
	return validate([]string{"database_host", "database_port", "database_name", "database_user", "database_password", "database_url"}, dc)
}

func (rc *RedisConfig) GetRedisAddr() string {
	if rc.Addr != "" {
		return rc.Addr
	}
	return fmt.Sprintf("%s:%d", rc.Host, rc.Port)
}

func (rc *RedisConfig) GetRedisExternalAddr() string {
	if rc.ExternalAddr != "" {
		return rc.ExternalAddr
	}
	return rc.GetRedisAddr()
}

// GetDatabaseURL returns the connection URL: database_url if it is set, otherwise one
// built from the individual fields. Credentials are percent-encoded, so a password
// containing @, :, / or ? cannot corrupt the URL.
func (db *DatabaseConfig) GetDatabaseURL() string {
	if db.DatabaseURL != "" {
		return db.DatabaseURL
	}
	sslmode := db.SSLMode
	if sslmode == "" {
		sslmode = "disable"
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(db.User, db.Password),
		Host:     net.JoinHostPort(db.Host, strconv.Itoa(db.Port)),
		Path:     "/" + db.Name,
		RawQuery: url.Values{"sslmode": {sslmode}}.Encode(),
	}
	return u.String()
}

// RedactedDatabaseURL is GetDatabaseURL with the password hidden, safe for logs and errors.
func (db *DatabaseConfig) RedactedDatabaseURL() string {
	u, err := url.Parse(db.GetDatabaseURL())
	if err != nil {
		return "<invalid database url>"
	}
	return u.Redacted()
}

func (db *DatabaseConfig) GetDatabaseExternalAddr() string {
	if db.ExternalAddr != "" {
		return db.ExternalAddr
	}
	return fmt.Sprintf("%s:%d", db.Host, db.Port)
}

func validate(required []string, config any) error {

	v := reflect.Indirect(reflect.ValueOf(config))

	if v.Kind() != reflect.Struct {
		return errors.New("config must be a struct or pointer to a struct")
	}

	t := v.Type()

	for _, fieldName := range required {
		found := false

		for i := 0; i < t.NumField(); i++ {
			field := t.Field(i)

			tag := strings.Split(field.Tag.Get("yaml"), ",")[0]
			if tag != fieldName {
				continue
			}

			found = true

			value := v.Field(i)
			if value.IsZero() {
				return fmt.Errorf("%s is required", fieldName)
			}

			break
		}

		if !found {
			return fmt.Errorf("unknown field %q", fieldName)
		}
	}

	return nil
}

func LoadConfig(path string) (AppConfig, error) {
	var config AppConfig
	out, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return AppConfig{}, errors.New("config file not found")
	}
	if os.IsPermission(err) {
		return AppConfig{}, fmt.Errorf("permission denied: %w", err)
	}
	if err != nil {
		return AppConfig{}, fmt.Errorf("read config: %w", err)
	}
	basePath := filepath.Dir(path)
	err = yamlx.Unmarshal(out, &config, yamlx.WithBasePath(basePath))
	if err != nil {
		return AppConfig{}, fmt.Errorf("Config file is not valid: %w", err)
	}

	if err := config.checkLedgerSecret(); err != nil {
		return AppConfig{}, err
	}

	// Resolve `vault:` references first: RPC URLs may be nothing but a reference
	// until then, so validating earlier would reject them.
	if config.Storage.Vault.Enabled {
		if err := config.resolveVaultSecrets(); err != nil {
			return AppConfig{}, fmt.Errorf("vault secrets: %w", err)
		}
	}

	if err := domain.ValidateChains(config.Chain.Domain()); err != nil {
		return AppConfig{}, fmt.Errorf("invalid chain registry:\n%w", err)
	}

	if config.Ledger.Enabled {
		if err := config.Ledger.Validate(); err != nil {
			return AppConfig{}, fmt.Errorf("invalid ledger config: %w", err)
		}
	}

	return config, nil
}

// checkLedgerSecret fails early and clearly when the ledger api_key points at
// Vault but Vault is switched off, instead of sending "vault:..." as the key.
func (c *AppConfig) checkLedgerSecret() error {
	if c.Ledger.Enabled && strings.Contains(c.Ledger.APIKey, vault.RefPrefix) && !c.Storage.Vault.Enabled {
		return errors.New("ledger.api_key is a vault reference but storage.vault is disabled")
	}
	return nil
}

// Chains returns the configured chains as domain types, keyed by name.
func (c *AppConfig) Chains() map[string]domain.Chain { return c.Chain.Domain() }

// OpenLedger builds the Blnk client. It fails if the ledger is disabled so
// callers that need it can't silently run without one.
func (c *AppConfig) OpenLedger() (*blnk.Client, error) {
	if !c.Ledger.Enabled {
		return nil, errors.New("ledger is disabled (set ledger.enabled)")
	}
	return blnk.New(c.Ledger.Config, blnk.WithUserAgent("nora"))
}

// OpenVault connects to the configured Vault. It fails if Vault is disabled so
// callers that need secrets can't silently run without them.
func (c *AppConfig) OpenVault(ctx context.Context) (*vault.Client, error) {
	if !c.Storage.Vault.Enabled {
		return nil, errors.New("vault is disabled (set storage.vault.enabled)")
	}
	return vault.New(ctx, c.Storage.Vault)
}

// resolveVaultSecrets replaces `vault:` references in the chain RPC endpoints and the ledger api_key.
func (c *AppConfig) resolveVaultSecrets() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client, err := c.OpenVault(ctx)
	if err != nil {
		return err
	}

	if c.Ledger.APIKey, err = vault.ResolveRefs(ctx, client, c.Ledger.APIKey); err != nil {
		return fmt.Errorf("ledger api_key: %w", err)
	}

	for name, chain := range c.Chain.Chains {
		var err error
		if chain.RPC.HTTP, err = vault.ResolveRefs(ctx, client, chain.RPC.HTTP); err != nil {
			return fmt.Errorf("chain %s http rpc: %w", name, err)
		}
		if chain.RPC.WSS, err = vault.ResolveRefs(ctx, client, chain.RPC.WSS); err != nil {
			return fmt.Errorf("chain %s wss rpc: %w", name, err)
		}
		c.Chain.Chains[name] = chain
	}
	return nil
}
