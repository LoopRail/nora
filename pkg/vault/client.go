package vault

import (
	"fmt"

	vaultapi "github.com/hashicorp/vault/api"
)

type Config struct {
	Address   string `yaml:"address"`
	Token     string `yaml:"token"`
	MountPath string `yaml:"mount_path"`
}

type Client struct {
	vault *vaultapi.Client
	mount string
}

func NewClient(cfg Config) (*Client, error) {
	if cfg.Address == "" {
		return nil, fmt.Errorf("vault address is required")
	}

	vaultCfg := vaultapi.DefaultConfig()
	vaultCfg.Address = cfg.Address

	client, err := vaultapi.NewClient(vaultCfg)
	if err != nil {
		return nil, fmt.Errorf("vault client: %w", err)
	}

	if cfg.Token != "" {
		client.SetToken(cfg.Token)
	}

	mount := cfg.MountPath
	if mount == "" {
		mount = "secret"
	}

	return &Client{vault: client, mount: mount}, nil
}

func (c *Client) GetSecret(path string) (map[string]interface{}, error) {
	secret, err := c.vault.Logical().Read(fmt.Sprintf("%s/data/%s", c.mount, path))
	if err != nil {
		return nil, fmt.Errorf("vault read %s: %w", path, err)
	}
	if secret == nil || secret.Data == nil {
		return nil, fmt.Errorf("vault secret not found: %s", path)
	}

	data, ok := secret.Data["data"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("vault secret data malformed: %s", path)
	}

	return data, nil
}

func (c *Client) GetSecretValue(path, key string) (string, error) {
	data, err := c.GetSecret(path)
	if err != nil {
		return "", err
	}

	val, ok := data[key]
	if !ok {
		return "", fmt.Errorf("vault key %q not found in %s", key, path)
	}

	return fmt.Sprintf("%v", val), nil
}
