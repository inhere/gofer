package commands

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"
	"github.com/inhere/gofer/internal/buildinfo"
)

func TestParseDefaultGatewayRoute(t *testing.T) {
	t.Parallel()
	const sample = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n" +
		"eth0\t00000000\t010011AC\t0003\t0\t0\t0\t00000000\t0\t0\t0\n" +
		"eth0\t000011AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n"
	assert.Eq(t, "172.17.0.1", parseDefaultGatewayRoute(strings.NewReader(sample)))
	assert.Eq(t, "", parseDefaultGatewayRoute(strings.NewReader("Iface\tDestination\tGateway\n")))
}

func TestProbeContainerServerOrderAndSkipOutsideContainer(t *testing.T) {
	origIn := inContainerFunc
	origGW := containerGatewayFunc
	origProbe := probeContainerHealth
	origPort := containerProbePortStr
	t.Cleanup(func() {
		inContainerFunc = origIn
		containerGatewayFunc = origGW
		probeContainerHealth = origProbe
		containerProbePortStr = origPort
	})

	t.Run("outside container does not probe", func(t *testing.T) {
		inContainerFunc = func() bool { return false }
		called := 0
		probeContainerHealth = func(context.Context, string) bool {
			called++
			return true
		}
		addr, ok := probeContainerServer()
		assert.False(t, ok)
		assert.Eq(t, "", addr)
		assert.Eq(t, 0, called)
	})

	t.Run("inside container probes in priority order and returns first reachable", func(t *testing.T) {
		inContainerFunc = func() bool { return true }
		containerGatewayFunc = func() string { return "172.17.0.1" }
		containerProbePortStr = func() string { return "8765" }
		var tried []string
		probeContainerHealth = func(_ context.Context, hostPort string) bool {
			tried = append(tried, hostPort)
			return hostPort == "192.168.65.254:8765"
		}
		addr, ok := probeContainerServer()
		assert.True(t, ok)
		assert.Eq(t, "192.168.65.254:8765", addr)
		assert.Eq(t, []string{
			"host.docker.internal:8765",
			"gateway.docker.internal:8765",
			"172.17.0.1:8765",
			"192.168.65.254:8765",
		}, tried)
	})
}

func TestHttpProbeContainerHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	hostPort := strings.TrimPrefix(srv.URL, "http://")
	assert.True(t, httpProbeContainerHealth(context.Background(), hostPort))
}

func TestInitClientPrefillsDetectedContainerServer(t *testing.T) {
	origIn := inContainerFunc
	origGW := containerGatewayFunc
	origProbe := probeContainerHealth
	origPort := containerProbePortStr
	t.Cleanup(func() {
		inContainerFunc = origIn
		containerGatewayFunc = origGW
		probeContainerHealth = origProbe
		containerProbePortStr = origPort
	})

	inContainerFunc = func() bool { return true }
	containerGatewayFunc = func() string { return "172.17.0.1" }
	containerProbePortStr = func() string { return "8765" }
	probeContainerHealth = func(_ context.Context, hostPort string) bool {
		return hostPort == "172.17.0.1:8765"
	}

	outPath := filepath.Join(t.TempDir(), ".env")
	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	c.Arg("target").WithValue("client")
	initOpts.config, initOpts.force, initOpts.project = outPath, false, false
	t.Cleanup(func() { initOpts.config, initOpts.force, initOpts.project = "", false, false })
	assert.NoErr(t, runInit(c, buildinfo.Info{}))

	raw, err := os.ReadFile(outPath)
	assert.NoErr(t, err)
	assert.Contains(t, string(raw), "\nGOFER_SERVER_ADDR=172.17.0.1:8765\n")
}

func TestWorkerInitUsesDetectedContainerServerWhenOmitted(t *testing.T) {
	origIn := inContainerFunc
	origGW := containerGatewayFunc
	origProbe := probeContainerHealth
	origPort := containerProbePortStr
	origOpts := workerInitOpts
	t.Cleanup(func() {
		inContainerFunc = origIn
		containerGatewayFunc = origGW
		probeContainerHealth = origProbe
		containerProbePortStr = origPort
		workerInitOpts = origOpts
	})

	inContainerFunc = func() bool { return true }
	containerGatewayFunc = func() string { return "172.17.0.1" }
	containerProbePortStr = func() string { return "8765" }
	probeContainerHealth = func(_ context.Context, hostPort string) bool {
		return hostPort == "172.17.0.1:8765"
	}

	cfgDir := t.TempDir()
	t.Setenv("GOFER_CONFIG_DIR", cfgDir)
	workerInitOpts = workerInitFlags{id: "w-container", server: ""}
	c := bindCmd(NewWorkerInitCmd(buildinfo.Info{}))
	err := runWorkerInit(c, buildinfo.Info{})
	// Token is absent, so runWorkerInit stops at token validation AFTER filling --server
	// from the container probe (rather than failing with "--server is required").
	assert.Err(t, err)
	assert.NotContains(t, err.Error(), "--server is required")
	assert.Eq(t, "http://172.17.0.1:8765", workerInitOpts.server)
}
