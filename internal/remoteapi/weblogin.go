package remoteapi

import (
	"errors"
	"log"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

// webLogin answers the door's web-login for c, a key the list still names:
// a one-time web sign-in link carrying the key's active read grants from the
// key list, never a write grant. A key without one gets no link; with web
// off, nor does any key.
func (h Handler) webLogin(m remotestate.Manager, c remotestate.Caller) ([]byte, uint32) {
	const op = remoteproto.OperationWebLogin
	refuse := func(code, message string) ([]byte, uint32) {
		body, _ := envelope(op, false, nil, code, message)
		return body, 1
	}
	if h.WebLogin == nil {
		return refuse("web_off", "web is off")
	}
	if m.Grants == nil {
		return refuse("unavailable", "remote access unavailable")
	}
	now, creator := h.now(), remotegrant.KeyListCreator(c.Key)
	var read []remotegrant.Grant
	for _, g := range m.Grants.All() {
		if g.CreatedBy == creator && g.Principal == c.Principal && g.Mode == remotegrant.ModeRead && g.Active(now) {
			read = append(read, g)
		}
	}
	if len(read) == 0 {
		return refuse("forbidden", "this key has no read grant")
	}
	url, err := h.WebLogin(c.Principal, read)
	switch {
	case errors.Is(err, remoteproto.ErrWebLoginLimited):
		return refuse("rate_limited", "too many web sign-in links; wait a minute")
	case err != nil:
		log.Printf("remote web login for %s not minted: %v", c.Principal, err)
		return refuse("unavailable", "web sign-in unavailable")
	}
	body, ok := envelope(op, true, remoteproto.WebLogin{URL: url}, "", "")
	if !ok {
		return body, 1
	}
	log.Printf("remote web login: link for %s (key %s)", c.Principal, c.Key)
	return body, 0
}
