package webserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// tokenTimeout bounds one token endpoint call.
const tokenTimeout = 10 * time.Second

// maxTokenReply bounds a token endpoint reply. An ID token is at most 16384
// characters (the web session contract); the rest of the reply is ignored.
const maxTokenReply = 64 << 10

var (
	idTokenShape = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	codeShape    = regexp.MustCompile(`^[\x21-\x7e]{1,1000}$`)
)

// newTokenClient is the client for issuers' token endpoints: certificates
// verified against the system roots, TLS 1.2 at least, no redirects followed
// (a redirect is a refusal) and every call bounded by tokenTimeout.
func newTokenClient() *http.Client {
	return &http.Client{
		Timeout: tokenTimeout,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:   tokenTimeout,
			ResponseHeaderTimeout: tokenTimeout,
			MaxIdleConns:          4,
			IdleConnTimeout:       time.Minute,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// random is n random bytes as base64url without padding.
func random(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// challenge is the PKCE S256 challenge of verifier (RFC 7636).
func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// issuers is benchd's web_config: the issuers a viewer may sign in with.
func (s *Server) issuers(ctx context.Context) ([]webproto.ConfigIssuer, error) {
	_, reply, err := s.relay.Do(ctx, http.MethodPost, "/v2/web/config", "", nil)
	if err != nil {
		return nil, err
	}
	got, err := webproto.ParseSessionReply(reply)
	if err != nil {
		return nil, err
	}
	c, ok := got.(*webproto.Config)
	if !ok {
		return nil, errors.New("web config: not a config reply")
	}
	return c.Issuers, nil
}

// issuer finds the configured issuer called name.
func (s *Server) issuer(ctx context.Context, name string) (webproto.ConfigIssuer, error) {
	list, err := s.issuers(ctx)
	if err != nil {
		return webproto.ConfigIssuer{}, err
	}
	for _, i := range list {
		if i.Name == name {
			return i, nil
		}
	}
	return webproto.ConfigIssuer{}, fmt.Errorf("web config: no issuer %q", name)
}

// redirectURI is where issuers send the browser back: the origin's
// /callback, as bench web-login builds its link from the same origin.
func (s *Server) redirectURI() string { return s.origin() + "/callback" }

// origin is this server's origin as browsers see it: web_public_url when
// set, else web_address (unmapped), without the scheme's default port, as
// browsers write it in Origin.
func (s *Server) origin() string {
	if s.public != "" {
		return s.public
	}
	a := s.address.Addr().Unmap()
	scheme, port := "https", uint16(443)
	if s.tls == nil && a.IsLoopback() {
		scheme, port = "http", 80
	}
	if s.address.Port() == port {
		if a.Is6() {
			return scheme + "://[" + a.String() + "]"
		}
		return scheme + "://" + a.String()
	}
	return scheme + "://" + netip.AddrPortFrom(a, s.address.Port()).String()
}

// authorizeURL is the authorization request: code flow, PKCE S256, the
// nonce benchd will check, and prompt=none for a quiet re-sign-in. The
// endpoint's own query parameters are kept unless one of these replaces it.
func (s *Server) authorizeURL(i webproto.ConfigIssuer, l login) (string, error) {
	u, err := url.Parse(i.AuthorizationEndpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Fragment != "" {
		return "", errors.New("web config: unusable authorization endpoint")
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", i.ClientID)
	q.Set("redirect_uri", s.redirectURI())
	q.Set("scope", "openid")
	q.Set("state", l.State)
	q.Set("nonce", l.Nonce)
	q.Set("code_challenge", challenge(l.Verifier))
	q.Set("code_challenge_method", "S256")
	q.Del("prompt")
	if l.Quiet {
		q.Set("prompt", "none")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// errToken is a token endpoint refusal or an unusable reply; the detail is a
// fixed class, never anything the issuer sent.
type errToken string

func (e errToken) Error() string { return "token endpoint: " + string(e) }

// exchange redeems code at the issuer's token endpoint: a form POST with the
// PKCE verifier, the client ID and the redirect URI, and no client secret.
// Only the ID token is read, unparsed; any access or refresh token in the
// reply is dropped.
func (s *Server) exchange(ctx context.Context, i webproto.ConfigIssuer, code, verifier string) (string, error) {
	u, err := url.Parse(i.TokenEndpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errToken("unusable endpoint")
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {s.redirectURI()},
		"client_id":     {i.ClientID},
		"code_verifier": {verifier},
	}
	ctx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", errToken("unusable endpoint")
	}
	req.Header = http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Accept": {"application/json"}, "User-Agent": {"bench-web"}}
	resp, err := s.tokens.Do(req)
	if err != nil {
		return "", errToken("unreachable")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenReply+1))
	switch {
	case err != nil:
		return "", errToken("unreadable reply")
	case len(raw) > maxTokenReply:
		return "", errToken("reply over 64 KiB")
	case resp.StatusCode != http.StatusOK:
		return "", errToken(fmt.Sprintf("status %d", resp.StatusCode))
	}
	if media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || media != "application/json" {
		return "", errToken("reply is not JSON")
	}
	var reply struct {
		IDToken string `json:"id_token"`
	}
	if json.Unmarshal(raw, &reply) != nil || len(reply.IDToken) > 16384 || !idTokenShape.MatchString(reply.IDToken) {
		return "", errToken("no usable id_token")
	}
	return reply.IDToken, nil
}
