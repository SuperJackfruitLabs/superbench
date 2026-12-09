package payloadfill

import (
	"errors"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadpolicy"
	"strings"
	"testing"
)

func TestCacheAccountMustBeItsOwnNoLoginAccount(t *testing.T) {
	p := payloadpolicy.Policy{DaemonUID: 990, DaemonGID: 990, PayloadUID: 991, PayloadGID: 991}
	passwd := "root:x:0:0:root:/root:/bin/bash\nsuperbench:x:990:990::/var/lib/superbench:/usr/sbin/nologin\nsuperbench-payload:x:991:991::/:/usr/sbin/nologin\nsuperbench-cache:x:992:992:SuperBench package store:/nonexistent:/usr/sbin/nologin\n"
	group := "root:x:0:\nsuperbench:x:990:superbench-web\nsuperbench-payload:x:991:\nsuperbench-cache:x:992:\n"
	a, err := ParseAccount(p, []byte(passwd), []byte(group))
	if err != nil || a != (Account{UID: 992, GID: 992}) {
		t.Fatalf("account %+v %v", a, err)
	}
	for name, c := range map[string][2]string{
		"missing":       {strings.Replace(passwd, "superbench-cache:", "other:", 1), group},
		"login shell":   {strings.Replace(passwd, "/nonexistent:/usr/sbin/nologin", "/nonexistent:/bin/sh", 1), group},
		"root":          {strings.Replace(passwd, ":992:992:", ":0:992:", 1), group},
		"daemon uid":    {strings.Replace(passwd, ":992:992:", ":990:992:", 1), group},
		"payload uid":   {strings.Replace(passwd, ":992:992:", ":991:992:", 1), group},
		"payload group": {strings.Replace(passwd, ":992:992:", ":992:991:", 1), strings.Replace(group, "superbench-cache:x:992:", "superbench-cache:x:991:", 1)},
		"twice":         {passwd + "superbench-cache:x:993:993::/:/usr/sbin/nologin\n", group},
		"shared uid":    {passwd + "other:x:992:500::/:/usr/sbin/nologin\n", group},
		"shared group":  {passwd + "other:x:500:992::/:/usr/sbin/nologin\n", group},
		"group members": {passwd, strings.Replace(group, "superbench-cache:x:992:", "superbench-cache:x:992:superbench", 1)},
		"no group":      {passwd, strings.Replace(group, "superbench-cache:x:992:\n", "", 1)},
		"group gid":     {passwd, strings.Replace(group, "superbench-cache:x:992:", "superbench-cache:x:999:", 1)},
		"bad uid":       {strings.Replace(passwd, ":992:992:", ":x:992:", 1), group},
	} {
		if _, err := ParseAccount(p, []byte(c[0]), []byte(c[1])); !errors.Is(err, ErrStore) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
