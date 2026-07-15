package tokens

import (
	"fmt"
	"os"

	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/emperorsixpacks/yamlx"
)

func Load(path string) (*config.TokensConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	var cfg config.TokensConfig
	if err := yamlx.Unmarshal(data, &cfg, yamlx.WithBasePath("config/")); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}

	return &cfg, nil
}
