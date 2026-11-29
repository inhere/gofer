package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
)

// FileInspection is what `gofer init server` and the offline commands need to know about a
// configuration file before they touch the database it points at (config-into-db design
// §架构 `init server` 第 1、2 步): whether the document — the main file and EVERY include
// fragment — carries the store marker, whether it holds a storage section of its own, and
// which database it resolves to.
type FileInspection struct {
	// Files lists the main file first, then the include fragments.
	Files []string
	// HasMarker is true when any file carries the `config_store` key, even an empty one.
	HasMarker bool
	// MarkerID is the id written in the marker ("" when absent or empty).
	MarkerID string
	// CustomStorage is true when the document holds a non-empty `storage` section.
	CustomStorage bool
	// DBPath is the database the document resolves to in the current environment.
	DBPath string
}

// InspectConfigFile reads the file at path and every include fragment WITHOUT validating or
// applying defaults. Any file that cannot be read, or that does not parse, is an error: the
// caller must refuse, never treat the unreadable part as "no marker" (a marker hiding in an
// unreadable include would be overwritten otherwise).
func InspectConfigFile(path string) (FileInspection, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return FileInspection{}, fmt.Errorf("read config %s: %w", path, err)
	}
	return InspectConfigContent(path, data)
}

// InspectConfigContent is InspectConfigFile for content that is not (yet) on disk: path
// anchors the include patterns, includes are read from disk.
func InspectConfigContent(path string, data []byte) (FileInspection, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return FileInspection{}, fmt.Errorf("resolve %s: %w", path, err)
	}
	cfg, err := decodeConfig(abs, data, os.ReadFile)
	if err != nil {
		return FileInspection{}, err
	}
	if err := cfg.recordSources(abs, data, os.ReadFile); err != nil {
		return FileInspection{}, err
	}
	out := FileInspection{
		Files:         cfg.SourceFiles(),
		HasMarker:     cfg.HasStoreMarker(),
		CustomStorage: !reflect.DeepEqual(cfg.Storage, StorageConfig{}),
	}
	out.MarkerID, _ = cfg.StoreMarkerID()
	db, err := cfg.ResolveDBPathChecked()
	if err != nil {
		return FileInspection{}, err
	}
	out.DBPath = db
	return out, nil
}
