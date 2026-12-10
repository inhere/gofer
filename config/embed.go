// Package configtmpl embeds the canonical gofer.example.yaml so that
// `gofer init` can write the same starter template that ships as the documented
// example — one source of truth, no drift between the example file and what init
// emits. The Go source lives next to the YAML (the //go:embed directive cannot
// reference parent directories), keeping config/gofer.example.yaml the single
// authoritative copy.
//
// Each template has an English twin (gofer.example.en.yaml / worker.example.en.yaml)
// that differs in its COMMENTS only: keys, values, indentation, blank lines and
// order are identical, which the language-pair test guards.
package configtmpl

import (
	_ "embed"

	"github.com/inhere/gofer/internal/i18n"
)

// ExampleYAML is the embedded contents of config/gofer.example.yaml. `gofer
// init` (target server) writes it verbatim for a zh-CN CLI; the example-parse
// test decodes it to guard against the template drifting away from the config
// structs.
//
//go:embed gofer.example.yaml
var ExampleYAML string

// ExampleYAMLEN is the English-commented twin of ExampleYAML.
//
//go:embed gofer.example.en.yaml
var ExampleYAMLEN string

// WorkerExampleYAML is the embedded contents of config/worker.example.yaml.
// `gofer init worker` writes it verbatim for a zh-CN CLI; a parse test decodes it
// into config.WorkerConfig to guard against drift.
//
//go:embed worker.example.yaml
var WorkerExampleYAML string

// WorkerExampleYAMLEN is the English-commented twin of WorkerExampleYAML.
//
//go:embed worker.example.en.yaml
var WorkerExampleYAMLEN string

// ExampleYAMLFor returns the server starter template whose comments are in lang:
// zh-CN keeps the Chinese-annotated file, every other language gets the English
// one. Only comments differ, so the generated config is the same either way.
func ExampleYAMLFor(lang i18n.Lang) string {
	if i18n.Resolve(lang) == i18n.ZhCN {
		return ExampleYAML
	}
	return ExampleYAMLEN
}

// WorkerExampleYAMLFor returns the worker starter template whose comments are in
// lang (see ExampleYAMLFor).
func WorkerExampleYAMLFor(lang i18n.Lang) string {
	if i18n.Resolve(lang) == i18n.ZhCN {
		return WorkerExampleYAML
	}
	return WorkerExampleYAMLEN
}
