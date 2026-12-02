package config

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// hostName is a DNS name, or an underscore-carrying name such as a Docker service, with an optional trailing dot.
var hostName = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_.-]*[A-Za-z0-9_])?\.?$`)

// hostPort returns the host of [IPv6]:port, or of host:port with an IPv4 address, a host name or no host (every
// interface). Its errors never quote addr, which may be an expanded secret.
func hostPort(addr string) (string, error) {
	if strings.HasPrefix(addr, "[") {
		ap, err := netip.ParseAddrPort(addr)
		if err != nil {
			return "", errors.New("bad [IPv6]:port")
		}
		return ap.Addr().String(), nil
	}
	host, port, ok := strings.Cut(addr, ":")
	switch {
	case !ok:
		return "", errors.New("missing port")
	case strings.Contains(port, ":"):
		return "", errors.New("an IPv6 address needs brackets, e.g. [::1]:4318")
	case host != "" && !hostName.MatchString(host):
		return "", errors.New("bad host")
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return "", errors.New("bad port")
	}
	return host, nil
}

// loopback reports whether addr only accepts connections from this machine.
func loopback(addr string) bool {
	host, err := hostPort(addr)
	if err != nil {
		return false
	}
	if strings.TrimSuffix(host, ".") == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// StatusAddr is the host:port a client on this machine reaches cfg's status endpoint on: listen.status with its
// `${env:…}` references expanded through lookup, and a listen-on-every-interface host (none, 0.0.0.0, [::]) replaced
// by loopback of the same family.
func StatusAddr(cfg Config, lookup Lookup) (string, error) {
	addr, err := expand(cfg.Listen.Status, lookup)
	if err != nil {
		return "", fmt.Errorf("listen.status: %w", err)
	}
	host, err := hostPort(addr)
	if err != nil {
		return "", fmt.Errorf("listen.status: %s is not host:port (%w)", shown(cfg.Listen.Status, addr), err)
	}
	port := addr[strings.LastIndex(addr, ":")+1:]
	if host == "" {
		return "127.0.0.1:" + port, nil
	}
	ip, err := netip.ParseAddr(host)
	switch {
	case err != nil || !ip.IsUnspecified():
		return addr, nil
	case ip.Is4():
		return "127.0.0.1:" + port, nil
	default:
		return "[::1]:" + port, nil
	}
}
