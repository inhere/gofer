package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/inhere/gofer/internal/config"
)

// MigrateConfig asks the server to move its file-mode configuration into the database
// (POST /v1/config/migrate); dryRun only reports what would happen.
func (c *Client) MigrateConfig(dryRun bool, rootAdmin string) (config.MigrateResult, error) {
	raw, err := json.Marshal(config.MigrateOptions{DryRun: dryRun, RootAdmin: rootAdmin})
	if err != nil {
		return config.MigrateResult{}, fmt.Errorf("encode the migrate request: %w", err)
	}
	var out config.MigrateResult
	if err := c.doJSON(http.MethodPost, "/v1/config/migrate", bytes.NewReader(raw), &out); err != nil {
		return config.MigrateResult{}, err
	}
	return out, nil
}

// ExportConfig fetches the merged configuration as YAML (GET /v1/config/export). Secret
// fields are masked unless includeSecrets, which only a root administrator may ask for.
func (c *Client) ExportConfig(includeSecrets bool) ([]byte, error) {
	path := "/v1/config/export"
	if includeSecrets {
		path += "?include_secrets=1"
	}
	resp, err := c.do(http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if err := errorFor(resp.StatusCode, data); err != nil {
		return nil, err
	}
	return data, nil
}
