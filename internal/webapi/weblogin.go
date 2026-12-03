package webapi

import (
	"errors"
	"net/netip"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

// WebLoginLimit is how many key sign-in links one principal may get per
// minute; websession's cap on outstanding codes applies as well.
const WebLoginLimit = 10

// WebLogin is the SSH door's web-login: a one-time key login code for
// principal, carrying only the read grants among grants, in the link
// <web_public_url>/key-login#<code>, or without a public URL
// http(s)://<web_address>/key-login#<code>. Plain http is only for a loopback
// address without TLS files. A principal past WebLoginLimit links in the last
// minute gets remoteproto.ErrWebLoginLimited.
func (h *Handler) WebLogin(principal string, grants []remotegrant.Grant) (string, error) {
	if !h.address.IsValid() {
		return "", errors.New("web: no web address")
	}
	var read []remotegrant.Grant
	for _, g := range grants {
		if g.Mode == remotegrant.ModeRead {
			read = append(read, g)
		}
	}
	if principal == "" || len(read) == 0 {
		return "", errors.New("web: a key sign-in needs a principal and a read grant")
	}
	if !h.allowLink(principal) {
		return "", remoteproto.ErrWebLoginLimited
	}
	code, err := h.sessions.MintKeyCode(principal, read)
	if err != nil {
		return "", err
	}
	if h.public != "" {
		return h.public + "/key-login#" + code, nil
	}
	addr := netip.AddrPortFrom(h.address.Addr().Unmap(), h.address.Port())
	scheme := "https"
	if !h.tls && addr.Addr().IsLoopback() {
		scheme = "http"
	}
	return scheme + "://" + addr.String() + "/key-login#" + code, nil
}

// allowLink counts one link for principal unless it had WebLoginLimit in the
// last minute. Links older than a minute are forgotten, for every principal.
func (h *Handler) allowLink(principal string) bool {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for p, at := range h.minted {
		i := 0
		for i < len(at) && !now.Before(at[i].Add(time.Minute)) {
			i++
		}
		if i == len(at) {
			delete(h.minted, p)
		} else {
			h.minted[p] = at[i:]
		}
	}
	if len(h.minted[principal]) >= WebLoginLimit {
		return false
	}
	h.minted[principal] = append(h.minted[principal], now)
	return true
}
