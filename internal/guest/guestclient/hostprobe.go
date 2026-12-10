package guestclient

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// DefaultProxyPort is the port `gofer tool proxy` listens on by default.
const DefaultProxyPort = "18767"

// hostRemote matches the remote "host" or "host:<port>": "this container's host", resolved by
// probing. It is meant for a visitor in a container that reaches the group's server through
// `gofer tool proxy` running on its own host.
var hostRemote = regexp.MustCompile(`^(?:https?://)?host(?::(\d{1,5}))?/?$`)

// hostCandidates lists the addresses a container may know its host by, most specific first.
// A variable so tests can point it at a local server.
var hostCandidates = func() []string {
	c := []string{"host.docker.internal", "gateway.docker.internal"}
	if gw := defaultGateway(); gw != "" {
		c = append(c, gw)
	}
	// Docker Desktop's fixed host address (newer releases, then older ones).
	return append(c, "192.168.65.254", "192.168.65.2")
}

// probeTimeout bounds one candidate; a wrong address usually fails at once (no name, refused).
var probeTimeout = 2 * time.Second

// resolveHostRemote turns a "host[:port]" remote into the first candidate address that answers the
// guest page asset (served by the proxy's /g/ routes). Any other remote is returned unchanged.
func (c *Client) resolveHostRemote(ctx context.Context, remote string) (string, error) {
	m := hostRemote.FindStringSubmatch(remote)
	if m == nil {
		return remote, nil
	}
	port := m[1]
	if port == "" {
		port = DefaultProxyPort
	}
	var tried []string
	for _, h := range hostCandidates() {
		base := "http://" + net.JoinHostPort(h, port)
		tried = append(tried, base)
		if c.probe(ctx, base+"/g/guest.css") {
			return base, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	return "", fmt.Errorf("guest: no host address answered on port %s (is `gofer tool proxy` running on the host?); tried %s",
		port, strings.Join(tried, ", "))
}

func (c *Client) probe(ctx context.Context, target string) bool {
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, target, nil)
	if err != nil {
		return false
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// defaultGateway reads the IPv4 default route on Linux (where containers run); elsewhere it has
// nothing to offer.
func defaultGateway() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		// Iface Destination Gateway ...; the default route has destination 00000000.
		if len(fields) < 3 || fields[1] != "00000000" {
			continue
		}
		b, err := hex.DecodeString(fields[2])
		if err != nil || len(b) != 4 {
			continue
		}
		ip := make(net.IP, 4)
		binary.BigEndian.PutUint32(ip, binary.LittleEndian.Uint32(b))
		if !ip.IsUnspecified() {
			return ip.String()
		}
	}
	return ""
}
