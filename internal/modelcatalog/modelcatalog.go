// Package modelcatalog loads the static model catalog that /v1/models
// replays: one JSON file per model under a local directory. It never
// touches the old implementation's live catalog directory.
package modelcatalog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Load returns every *.json file directly under dir, each decoded as a
// single model object. A missing directory returns an empty catalog;
// decode errors surface for the first offending file so the operator
// sees which fixture is broken.
func Load(dir string) ([]any, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []any{}, nil
		}
		return nil, fmt.Errorf("read model catalog dir: %w", err)
	}
	models := []any{}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", entry.Name(), err)
		}
		var model any
		if err := json.Unmarshal(raw, &model); err != nil {
			return nil, fmt.Errorf("decode %s: %w", entry.Name(), err)
		}
		if model, ok := model.(map[string]any); ok {
			if _, hasID := model["id"]; !hasID {
				return nil, fmt.Errorf("decode %s: missing id field", entry.Name())
			}
		} else {
			return nil, fmt.Errorf("decode %s: model must be a JSON object", entry.Name())
		}
		models = append(models, model)
	}
	if models == nil {
		models = []any{}
	}
	return models, nil
}
