package config

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
)

type AppConfig struct {
	storage StorageConfig `yaml:"storage,required"`
}

type StorageConfig struct {
	Environment string         `yaml:"env"`
	Redis       RedisConfig    `yaml:"redis,required"`
	Database    DatabaseConfig `yaml:"database,required"`
}

type RedisConfig struct {
	Addr     string `yaml:"redis_addr,omitempty"`
	Port     int    `yaml:"redis_port,omitempty"`
	Host     string `yaml:"redis_host,omitempty"`
	Password string `yaml:"redis_password,omitempty"`
}

type DatabaseConfig struct {
	DB          string `yaml:"database_db,omitempty,enum=postgres|mysql"`
	Host        string `yaml:"database_host,omitempty"`
	Port        int    `yaml:"database_port,omitempty"`
	Name        string `yaml:"database_name,omitempty"`
	User        string `yaml:"database_user,omitempty"`
	Password    string `yaml:"database_password,omitempty"`
	DatabaseURL string `yaml:"database_url,omitempty"`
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

func (db *DatabaseConfig) GetDatabaseURL() string {
	if db.DatabaseURL != "" {
		return db.DatabaseURL
	}
	return fmt.Sprintf("%s://%s:%s@%s:%d/%s?sslmode=disable", db.DB, db.User, db.Password, db.Host, db.Port, db.Name)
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
