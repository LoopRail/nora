package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/LoopRail/nora/pkg/vault"
	"github.com/emperorsixpacks/yamlx"
)

type AppConfig struct {
	Env           EnvConfig           `yaml:"env,required"`
	Storage       StorageConfig       `yaml:"storage,required"`
	Server        ServerConfig        `yaml:"server,required"`
	Chain         TokensConfig        `yaml:"chain,required"`
	Indexer       IndexerConfig       `yaml:"indexer,required"`
	Observability ObservabilityConfig `yaml:"observability,omitempty"`
}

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

type VaultConfig struct {
	Enabled   bool   `yaml:"enabled,omitempty"`
	Address   string `yaml:"address,omitempty"`
	Token     string `yaml:"token,omitempty"`
	MountPath string `yaml:"mount_path,omitempty"`
}

type ServerConfig struct {
	Port int    `yaml:"port,required"`
	Host string `yaml:"host,required"`
}

type StorageConfig struct {
	Redis    RedisConfig    `yaml:"redis,required"`
	Database DatabaseConfig `yaml:"database,required"`
	Vault    VaultConfig    `yaml:"vault,omitempty"`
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
	DB           string `yaml:"database_db,omitempty,enum=postgres|mysql"`
	Host         string `yaml:"database_host,omitempty"`
	Port         int    `yaml:"database_port,omitempty"`
	ExternalAddr string `yaml:"database_external_addr,omitempty"`
	Name         string `yaml:"database_name,omitempty"`
	User         string `yaml:"database_user,omitempty"`
	Password     string `yaml:"database_password,omitempty"`
	DatabaseURL  string `yaml:"database_url,omitempty"`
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

func (db *DatabaseConfig) GetDatabaseURL() string {
	if db.DatabaseURL != "" {
		return db.DatabaseURL
	}
	return fmt.Sprintf("%s://%s:%s@%s:%d/%s?sslmode=disable", db.DB, db.User, db.Password, db.Host, db.Port, db.Name)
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

	if config.Storage.Vault.Enabled {
		if err := config.resolveVaultSecrets(); err != nil {
			return AppConfig{}, fmt.Errorf("vault secrets: %w", err)
		}
	}

	return config, err
}

func (c *AppConfig) resolveVaultSecrets() error {
	vaultClient, err := vault.NewClient(vault.Config{
		Address:   c.Storage.Vault.Address,
		Token:     c.Storage.Vault.Token,
		MountPath: c.Storage.Vault.MountPath,
	})
	if err != nil {
		return err
	}

	for name, chain := range c.Chain.Chains {
		if chain.NetworkType == "evm" {
			if strings.Contains(chain.RPC.HTTP, "vault:") {
				resolved, err := resolveVaultRefs(vaultClient, chain.RPC.HTTP)
				if err != nil {
					return fmt.Errorf("chain %s http rpc: %w", name, err)
				}
				chain.RPC.HTTP = resolved
			}
			if chain.RPC.WSS != "" && strings.Contains(chain.RPC.WSS, "vault:") {
				resolved, err := resolveVaultRefs(vaultClient, chain.RPC.WSS)
				if err != nil {
					return fmt.Errorf("chain %s wss rpc: %w", name, err)
				}
				chain.RPC.WSS = resolved
			}
		}
		if chain.NetworkType == "svm" {
			if strings.Contains(chain.RPC.HTTP, "vault:") {
				resolved, err := resolveVaultRefs(vaultClient, chain.RPC.HTTP)
				if err != nil {
					return fmt.Errorf("chain %s http rpc: %w", name, err)
				}
				chain.RPC.HTTP = resolved
			}
		}
		c.Chain.Chains[name] = chain
	}

	return nil
}

func resolveVaultRefs(client *vault.Client, value string) (string, error) {
	for {
		idx := strings.Index(value, "vault:")
		if idx == -1 {
			break
		}

		rest := value[idx+6:]
		end := strings.IndexAny(rest, " \"'")
		if end == -1 {
			end = len(rest)
		}

		ref := rest[:end]
		parts := strings.SplitN(ref, "/", 2)
		secretPath := parts[0]
		key := "value"
		if len(parts) > 1 {
			key = parts[1]
		}

		secretVal, err := client.GetSecretValue(secretPath, key)
		if err != nil {
			return "", fmt.Errorf("resolve vault:%s: %w", ref, err)
		}

		value = value[:idx] + secretVal + value[idx+6+end:]
	}

	return value, nil
}
