package remoteproto

import (
	"errors"
	"strings"
	"testing"
)

var testCode = strings.Repeat("Ab0_-", 8) + "xyz" // 43 base64url characters

func TestParseDoorCommandWebLogin(t *testing.T) {
	if got, err := ParseDoorCommand("web-login"); err != nil || got != (DoorCommand{WebLogin: true}) {
		t.Fatal("web-login", got, err)
	}
	for _, raw := range []string{"web-login ", " web-login", "web-login k", "oidc web-login", "Web-login", "web-login\n", "read web-login x"} {
		if got, err := ParseDoorCommand(raw); !errors.Is(err, ErrInvalid) || got != (DoorCommand{}) {
			t.Errorf("%q: accepted %v %v", raw, got, err)
		}
	}
	if OperationWebLogin != "web_login" || DoorWebLogin != "web-login" {
		t.Error("web login constants")
	}
}

func TestValidWebLoginURL(t *testing.T) {
	for _, u := range []string{
		"https://100.64.0.1:8443/key-login#" + testCode,
		"https://[fd00::1]:443/key-login#" + testCode,
		"http://127.0.0.1:8080/key-login#" + testCode,
		"http://[::1]:8080/key-login#" + testCode,
		// web_public_url: a DNS name, with or without a port.
		"https://b1.hosts.example.dev/key-login#" + testCode,
		"https://bench-1.example.org:8443/key-login#" + testCode,
	} {
		if !ValidWebLoginURL(u) {
			t.Errorf("refused %s", u)
		}
	}
	for _, u := range []string{
		"",
		"http://100.64.0.1:8080/key-login#" + testCode, // plain HTTP off loopback
		"https://100.64.0.1:8443/key-login#" + testCode[1:],
		"https://100.64.0.1:8443/key-login#" + testCode + "x",
		"https://100.64.0.1:8443/key-login#" + testCode[1:] + "=",
		"https://100.64.0.1:8443/other#" + testCode,
		"https://100.64.0.1:8443/key-login?x=1#" + testCode,
		"https://u@100.64.0.1:8443/key-login#" + testCode,
		"https:///key-login#" + testCode,
		"javascript:alert(1)//key-login#" + testCode,
		"file:///key-login#" + testCode,
		"-https://h/key-login#" + testCode,
		"https://h:1/key-login#" + testCode + "\n",
		"http://b1.hosts.example.dev/key-login#" + testCode, // a name only over https
		"https://B1.hosts.example.dev/key-login#" + testCode,
		"https://localhost/key-login#" + testCode,
		"https://b1.hosts.example.dev:0/key-login#" + testCode,
		"https://b1.hosts.example.dev:08443/key-login#" + testCode,
		"https://b1.hosts.example.dev./key-login#" + testCode,
		"https://-b1.example.dev/key-login#" + testCode,
		"https://b1_x.example.dev/key-login#" + testCode,
		"https://203.0.113/key-login#" + testCode,
		"https://b1.hosts.example.dev/key-login/#" + testCode,
	} {
		if ValidWebLoginURL(u) {
			t.Errorf("accepted %q", u)
		}
	}
}

func TestParseWebLoginReply(t *testing.T) {
	env := func(op, body string) []byte {
		return []byte(`{"version":"` + Version + `","operation":"` + op + `",` + body + `}`)
	}
	u := "https://100.64.0.1:8443/key-login#" + testCode
	if got, err := ParseWebLoginReply(env(OperationWebLogin, `"ok":true,"result":{"url":"`+u+`"}`)); err != nil || got.URL != u {
		t.Fatal("ok reply", got, err)
	}
	var api *APIError
	if _, err := ParseWebLoginReply(env(OperationWebLogin, `"ok":false,"error":{"code":"web_off","message":"web is off"}`)); !errors.As(err, &api) || api.Code != "web_off" {
		t.Fatal("refusal not an APIError", err)
	}
	for name, raw := range map[string][]byte{
		"unknown-result-field": env(OperationWebLogin, `"ok":true,"result":{"url":"`+u+`","x":1}`),
		"wrong-operation":      env(OperationKeyCredential, `"ok":true,"result":{"url":"`+u+`"}`),
		"bad-url":              env(OperationWebLogin, `"ok":true,"result":{"url":"javascript:alert(1)"}`),
		"not-json":             []byte("hello"),
	} {
		if _, err := ParseWebLoginReply(raw); !errors.Is(err, ErrResponse) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
