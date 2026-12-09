package egress

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// Rule is one entry of an egress allowlist: a host, a wildcard for the
// names under a domain, or any host, with an optional port.
type Rule struct {
	Host string // lower case, no trailing dot; for a wildcard the domain after "*."
	// Wildcard matches names under Host ("*.example.com" matches
	// a.example.com and a.b.example.com, not example.com itself).
	Wildcard bool
	Any      bool // "*": every host
	Port     int  // 0 is any port
}

func (r Rule) String() string {
	h := r.Host
	switch {
	case r.Any:
		h = "*"
	case r.Wildcard:
		h = "*." + r.Host
	case strings.Contains(h, ":"):
		h = "[" + h + "]"
	}
	if r.Port != 0 {
		return h + ":" + strconv.Itoa(r.Port)
	}
	return h
}

// ParseRule reads one allowlist entry: "api.github.com", "*.npmjs.org",
// "pypi.org:443", "*" (any host), "*:443", "203.0.113.7" or
// "[2001:db8::1]:443". There is no scheme and no path.
func ParseRule(s string) (Rule, error) {
	raw := s
	s = strings.TrimSpace(s)
	bad := func(why string) (Rule, error) { return Rule{}, fmt.Errorf("egress allow %q: %s", raw, why) }
	if s == "" {
		return bad("is empty")
	}
	if strings.Contains(s, "://") || strings.ContainsAny(s, "/?#@ \t") {
		return bad("name a host and optional port, like api.github.com or pypi.org:443, without a scheme or path")
	}
	host, port := s, 0
	switch {
	case strings.HasPrefix(s, "["):
		h, p, err := net.SplitHostPort(s)
		if err != nil {
			if !strings.HasSuffix(s, "]") {
				return bad("is not [IPv6] or [IPv6]:port")
			}
			h = strings.Trim(s, "[]")
		} else if port, err = parsePort(p); err != nil {
			return bad(err.Error())
		}
		host = h
	case strings.Count(s, ":") == 1:
		h, p, _ := strings.Cut(s, ":")
		var err error
		if port, err = parsePort(p); err != nil {
			return bad(err.Error())
		}
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	r := Rule{Port: port}
	switch {
	case host == "*":
		r.Any = true
		return r, nil
	case strings.HasPrefix(host, "*."):
		r.Wildcard = true
		host = host[2:]
	}
	if strings.Contains(host, "*") {
		return bad(`a wildcard is allowed only as "*" or a leading "*."`)
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if r.Wildcard {
			return bad("a wildcard needs a domain name, not an address")
		}
		if a.Zone() != "" {
			return bad("an address with a zone is not allowed")
		}
		r.Host = a.Unmap().String()
		return r, nil
	}
	if err := checkName(host); err != nil {
		return bad(err.Error())
	}
	r.Host = host
	return r, nil
}

func parsePort(p string) (int, error) {
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("port %q must be a number from 1 to 65535", p)
	}
	return n, nil
}

// checkName accepts DNS names: labels of letters, digits, hyphens and
// underscores, joined by dots.
func checkName(h string) error {
	if h == "" || len(h) > 253 {
		return errors.New("is not a host name")
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 {
			return errors.New("is not a host name")
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
				return fmt.Errorf("has %q, which a host name cannot contain", c)
			}
		}
	}
	return nil
}

// ParseRules reads a whole allowlist.
func ParseRules(list []string) ([]Rule, error) {
	var out []Rule
	var errs []error
	for _, s := range list {
		r, err := ParseRule(s)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, r)
	}
	return out, errors.Join(errs...)
}

// NormalizeHost is a host as rules compare it: lower case, no brackets, no
// trailing dot, an IPv4-mapped IPv6 address as plain IPv4.
func NormalizeHost(h string) string {
	h = strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Unmap().String()
	}
	return h
}

// Match reports whether the rule covers a connection to host and port.
// host must be normalized (NormalizeHost).
func (r Rule) Match(host string, port int) bool {
	if r.Port != 0 && r.Port != port {
		return false
	}
	switch {
	case r.Any:
		return true
	case r.Wildcard:
		return strings.HasSuffix(host, "."+r.Host)
	}
	return host == r.Host
}

// Policy is an agent's egress allowlist.
type Policy struct {
	Rules []Rule
	// Private lets commands reach loopback, private, link-local,
	// carrier-NAT and cloud metadata addresses; otherwise they are refused
	// after DNS resolution even when the name is allowed.
	Private bool
}

// Allowed reports whether a connection to host:port is on the list. It
// does not look at addresses; the proxy checks those after resolving.
func (p Policy) Allowed(host string, port int) bool {
	host = NormalizeHost(host)
	for _, r := range p.Rules {
		if r.Match(host, port) {
			return true
		}
	}
	return false
}

// Describe is the allowlist for messages: "api.github.com, *.npmjs.org"
// or "nothing".
func (p Policy) Describe() string {
	if len(p.Rules) == 0 {
		return "nothing"
	}
	parts := make([]string, len(p.Rules))
	for i, r := range p.Rules {
		parts[i] = r.String()
	}
	return strings.Join(parts, ", ")
}
