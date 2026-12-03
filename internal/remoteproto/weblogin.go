package remoteproto

import (
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const (
	// DoorWebLogin is the SSH door's command for a one-time web sign-in link
	// with a listed key; OperationWebLogin is its reply.
	DoorWebLogin      = "web-login"
	OperationWebLogin = "web_login"
)

// ErrWebLoginLimited is a web-login refused because the principal asked for
// too many links in the last minute.
var ErrWebLoginLimited = errors.New("too many web sign-in links; wait a minute")

// WebLogin is the door's web-login reply: the one-time sign-in link,
// http(s)://<web_address>/key-login#<code>. The code is in the fragment, so
// it reaches no server log or Referer.
type WebLogin struct {
	URL string `json:"url"`
}

var keyLoginCode = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// ValidWebLoginURL reports whether u is a web sign-in link and nothing else:
// https to an IP address and port or to a lower-case DNS name (web_public_url,
// with an optional port), or http only to a loopback address, the path
// /key-login, no user or query, and a 43-character base64url code as the
// fragment.
func ValidWebLoginURL(u string) bool {
	p, err := url.Parse(u)
	if err != nil || p.User != nil || p.Opaque != "" || p.RawQuery != "" || p.ForceQuery || p.Path != "/key-login" || p.RawPath != "" || !keyLoginCode.MatchString(p.Fragment) || p.String() != u {
		return false
	}
	if p.Scheme == "https" && webHost(p.Host) {
		return true
	}
	addr, err := netip.ParseAddrPort(p.Host)
	if err != nil || addr.Addr().Zone() != "" || addr.Port() == 0 || addr.Addr().IsUnspecified() {
		return false
	}
	return p.Scheme == "https" || p.Scheme == "http" && addr.Addr().IsLoopback()
}

// webHost is <hostname> or <hostname>:<port> as activation accepts
// web_public_url's: labels of a-z, 0-9 and '-' (not at either end), at least
// two, the last not all digits; a port 1 to 65535 without a leading zero.
func webHost(h string) bool {
	host, port, hasPort := strings.Cut(h, ":")
	if hasPort {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 || port[0] == '0' {
			return false
		}
	}
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if !dnsLabel.MatchString(l) {
			return false
		}
	}
	_, err := strconv.ParseUint(labels[len(labels)-1], 10, 64)
	return err != nil
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ParseWebLoginReply reads the SSH door's stdout for web-login: the strict
// web_login envelope with a valid link, ok:false returned as its *APIError.
func ParseWebLoginReply(raw []byte) (WebLogin, error) {
	var w WebLogin
	result, err := ParseResponse(raw, http.StatusOK, OperationWebLogin)
	if err != nil {
		if _, err = ParseResponse(raw, http.StatusServiceUnavailable, OperationWebLogin); err == nil {
			err = ErrResponse
		}
		return w, err
	}
	if err := Decode(result, &w); err != nil || !ValidWebLoginURL(w.URL) {
		return WebLogin{}, ErrResponse
	}
	return w, nil
}
