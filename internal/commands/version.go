package commands

import (
	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/buildinfo"
)

// NewVersionCmd builds the top-level `gofer version` command: the same version
// information `gofer --version` prints, available as a plain subcommand (gcli
// offers the flag form only). The version value is the build's display version —
// "0.1.0-dev" when the binary was never stamped, which is what --version shows
// then too.
func NewVersionCmd(info buildinfo.Info) *gcli.Command {
	return &gcli.Command{
		Name: "version",
		Desc: cliText("cli.version.desc"),
		Func: func(c *gcli.Command, _ []string) error {
			printVersion(c, info)
			return nil
		},
	}
}

// printVersion writes the version line `gofer version` prints.
func printVersion(c *gcli.Command, info buildinfo.Info) {
	c.Println(cliText("cli.version.line", "version", appVersion(info)))
}

// appVersion is the version string the app reports, shared by `--version`
// (NewAppWithBuildInfo sets app.Version from it) and `gofer version`.
func appVersion(info buildinfo.Info) string {
	if v := info.DisplayVersion(); v != "" {
		return v
	}
	return "0.1.0-dev" // gcli's placeholder for an unstamped build
}
