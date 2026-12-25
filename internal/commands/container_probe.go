package commands

import (
	"bufio"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/config"
)

const containerProbeTimeout = 400 * time.Millisecond

// Seams swapped in unit tests so container detection and health probing are deterministic
// and never make real network calls outside an actual container.
var (
	inContainerFunc       = detectInContainer
	containerGatewayFunc  = linuxDefaultGateway
	probeContainerHealth  = httpProbeContainerHealth
	containerProbePortStr = defaultContainerProbePort
)

// detectInContainer reports whether the CLI is running inside a Linux/Docker/Podman
// container. On normal host machines it returns false immediately so init commands do
// zero network probing.
func detectInContainer() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return true
	}
	if strings.TrimSpace(os.Getenv("container")) != "" {
		return true
	}
	data, err := os.ReadFile("/proc/1/cgroup")
	if err != nil {
		return false
	}
	low := strings.ToLower(string(data))
	for _, marker := range []string{"docker", "containerd", "kubepods", "podman"} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func defaultContainerProbePort() string {
	_, port, err := net.SplitHostPort(config.DefaultAddr)
	if err == nil && strings.TrimSpace(port) != "" {
		return port
	}
	return "8765"
}

// linuxDefaultGateway parses the default IPv4 gateway from /proc/net/route.
func linuxDefaultGateway() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	return parseDefaultGatewayRoute(f)
}

// parseDefaultGatewayRoute reads Linux /proc/net/route text and returns the first IPv4
// default route gateway (Destination == "00000000"), decoded from little-endian hex.
func parseDefaultGatewayRoute(r io.Reader) string {
	sc := bufio.NewScanner(r)
	first := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if first {
			first = false
			continue // header row
		}
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[1] != "00000000" {
			continue
		}
		raw, err := hex.DecodeString(fields[2])
		if err != nil || len(raw) != 4 {
			continue
		}
		ip := net.IPv4(raw[3], raw[2], raw[1], raw[0])
		if ip.IsUnspecified() {
			continue
		}
		return ip.String()
	}
	return ""
}

// containerHostCandidates returns the ordered, de-duplicated host candidates a container
// tries when looking for a gofer server running on its host machine (gofer-kv7e).
func containerHostCandidates() []string {
	raw := []string{
		"host.docker.internal",
		"gateway.docker.internal",
		strings.TrimSpace(containerGatewayFunc()),
		"192.168.65.254",
		"192.168.65.2",
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, host := range raw {
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		out = append(out, host)
	}
	return out
}

func httpProbeContainerHealth(ctx context.Context, hostPort string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+hostPort+"/health", nil)
	if err != nil {
		return false
	}
	cli := &http.Client{Timeout: containerProbeTimeout}
	resp, err := cli.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// probeContainerServer tries containerHostCandidates against /health when running inside
// a container, returning the first reachable "host:port" address. Outside a container it
// returns ("", false) without touching the network.
func probeContainerServer() (string, bool) {
	if !inContainerFunc() {
		return "", false
	}
	port := containerProbePortStr()
	for _, host := range containerHostCandidates() {
		addr := net.JoinHostPort(host, port)
		ctx, cancel := context.WithTimeout(context.Background(), containerProbeTimeout)
		ok := probeContainerHealth(ctx, addr)
		cancel()
		if ok {
			return addr, true
		}
	}
	return "", false
}

// applyClientEnvServerAddr injects a detected server address into the client .env
// template when serverAddr is non-empty, leaving the template untouched otherwise.
func applyClientEnvServerAddr(content, serverAddr string) string {
	serverAddr = strings.TrimSpace(serverAddr)
	if serverAddr == "" {
		return content
	}
	return strings.Replace(content, "\nGOFER_SERVER_ADDR=\n", fmt.Sprintf("\nGOFER_SERVER_ADDR=%s\n", serverAddr), 1)
}
