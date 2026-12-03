package remoteapi

import (
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

func TestDoorWebLoginMintsCode(t *testing.T) {
	f, lines := doorFixture(t)
	code := strings.Repeat("Ab0_-", 8) + "xyz"
	var asked []string
	var carried [][]remotegrant.Grant
	f.h.WebLogin = func(principal string, grants []remotegrant.Grant) (string, error) {
		asked, carried = append(asked, principal), append(carried, grants)
		return "https://100.64.0.9:8443/key-login#" + code, nil
	}
	body, exit := f.ask(t, lines["bob"], "web-login")
	var got remoteproto.WebLogin
	decoded(t, int(200+exit), body, "web_login", &got)
	if got.URL != "https://100.64.0.9:8443/key-login#"+code || len(code) != 43 {
		t.Fatal("url", got.URL)
	}
	// One mint, for the listed key's principal, with that key's read grants
	// alone: never its write grant.
	if len(asked) != 1 || asked[0] != "bob" || len(carried[0]) != 1 {
		t.Fatal("minted for", asked, carried)
	}
	if g := carried[0][0]; g.Mode != remotegrant.ModeRead || g.CreatedBy != remotegrant.KeyListCreator("bob") || g.Principal != "bob" {
		t.Fatal("carried grant", g)
	}

	// A listed key without a read grant gets no code.
	body, exit = f.ask(t, lines["eve"], "web-login")
	if exit != 1 || strings.Contains(string(body), "key-login") {
		t.Fatal("eve", exit, string(body))
	}
	refusal(t, body, "web_login", "forbidden")
	if len(asked) != 1 {
		t.Fatal("minted for a key without read grants", asked)
	}

	// Same principal, same grants as the SSH door: an operator's read grant
	// for eve's principal, which eve watches with, also gets her a link.
	g := f.added(t, operator, "principal", "eve", "key", "card")
	if c, _ := f.door(t, lines["eve"], "read card"); c.GrantID != g.GrantID {
		t.Fatal("eve watches under", c.GrantID)
	}
	body, exit = f.ask(t, lines["eve"], "web-login")
	decoded(t, int(200+exit), body, "web_login", &got)
	if len(asked) != 2 || asked[1] != "eve" || len(carried[1]) != 1 || carried[1][0].ID != g.GrantID || carried[1][0].Mode != remotegrant.ModeRead {
		t.Fatal("eve's link", asked, carried)
	}

	// The per-principal limit is the door's refusal, not a URL.
	f.h.WebLogin = func(string, []remotegrant.Grant) (string, error) { return "", remoteproto.ErrWebLoginLimited }
	body, _ = f.ask(t, lines["bob"], "web-login")
	refusal(t, body, "web_login", "rate_limited")

	// web off: no WebLogin.
	f.h.WebLogin = nil
	body, exit = f.ask(t, lines["bob"], "web-login")
	if exit != 1 {
		t.Fatal("web off exit", exit)
	}
	refusal(t, body, "web_login", "web_off")

	// An unlisted key is refused before anything else.
	f.h.WebLogin = func(string, []remotegrant.Grant) (string, error) {
		t.Fatal("minted for an unlisted key")
		return "", nil
	}
	fp, _ := remoteca.Fingerprint(lines["bob"])
	bob, _ := f.m.Lookup(fp)
	body, _ = f.h.Answer(t.Context(), bob, ed25519Line(t), "web-login")
	refusal(t, body, "web_login", "forbidden")
}
