package payloadwire

import (
	"errors"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitident"
)

func validSession() SessionRequest {
	return SessionRequest{Version: SessionVersion, Key: "example", LayoutID: strings.Repeat("a", 32), PolicyDigest: strings.Repeat("b", 64), Scope: Scope{ID: strings.Repeat("c", 32), HostID: strings.Repeat("d", 64), BootID: "01234567-89ab-cdef-0123-456789abcdef"}, Mode: "shell", Access: "write"}
}

func TestSessionRequestValidate(t *testing.T) {
	cases := []struct {
		name string
		edit func(*SessionRequest)
		ok   bool
	}{
		{"shell", func(r *SessionRequest) {}, true},
		{"shell with term", func(r *SessionRequest) { r.Term = "xterm-256color" }, true},
		{"exec", func(r *SessionRequest) { r.Mode, r.Command = "exec", "echo hi; pwd" }, true},
		{"exec with term", func(r *SessionRequest) { r.Mode, r.Command, r.Term = "exec", "tty", "screen.linux+x_1" }, true},
		{"exec at limit", func(r *SessionRequest) { r.Mode, r.Command = "exec", strings.Repeat("x", MaxSessionCommand) }, true},
		{"sftp", func(r *SessionRequest) { r.Mode = "sftp" }, true},
		{"exec without command", func(r *SessionRequest) { r.Mode = "exec" }, false},
		{"exec over limit", func(r *SessionRequest) { r.Mode, r.Command = "exec", strings.Repeat("x", MaxSessionCommand+1) }, false},
		{"exec NUL", func(r *SessionRequest) { r.Mode, r.Command = "exec", "a\x00b" }, false},
		{"exec invalid UTF-8", func(r *SessionRequest) { r.Mode, r.Command = "exec", "a\xffb" }, false},
		{"shell with command", func(r *SessionRequest) { r.Command = "id" }, false},
		{"sftp with command", func(r *SessionRequest) { r.Mode, r.Command = "sftp", "id" }, false},
		{"sftp with term", func(r *SessionRequest) { r.Mode, r.Term = "sftp", "xterm" }, false},
		{"unknown mode", func(r *SessionRequest) { r.Mode = "git" }, false},
		{"empty mode", func(r *SessionRequest) { r.Mode = "" }, false},
		{"term space", func(r *SessionRequest) { r.Term = "x term" }, false},
		{"term newline", func(r *SessionRequest) { r.Term = "xterm\n" }, false},
		{"term too long", func(r *SessionRequest) { r.Term = strings.Repeat("x", 65) }, false},
		{"term at limit", func(r *SessionRequest) { r.Term = strings.Repeat("x", 64) }, true},
		{"payload version", func(r *SessionRequest) { r.Version = Version }, false},
		{"bad key", func(r *SessionRequest) { r.Key = "../x" }, false},
		{"bad layout", func(r *SessionRequest) { r.LayoutID = "A" }, false},
		{"bad digest", func(r *SessionRequest) { r.PolicyDigest = "b" }, false},
		{"bad scope", func(r *SessionRequest) { r.Scope.ID = "../cgroup" }, false},
		{"bad host", func(r *SessionRequest) { r.Scope.HostID = "" }, false},
		{"bad boot", func(r *SessionRequest) { r.Scope.BootID = "boot" }, false},
	}
	for _, c := range cases {
		r := validSession()
		c.edit(&r)
		err := r.Validate()
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrRequest) {
			t.Errorf("%s: %v", c.name, err)
		}
		raw, bytesErr := r.Bytes()
		if (bytesErr == nil) != c.ok {
			t.Errorf("%s bytes: %v", c.name, bytesErr)
		}
		if c.ok {
			parsed, err := ParseSessionRequest(raw)
			if err != nil || parsed != r {
				t.Errorf("%s round trip: %v", c.name, err)
			}
		}
	}
}

func TestParseSessionRequestRefusesNonCanonical(t *testing.T) {
	raw, err := validSession().Bytes()
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, bad := range []string{
		strings.Replace(text, `"Mode":"shell"`, `"Mode":"shell","Extra":1`, 1),
		strings.Replace(text, `{"Version"`, `{"Mode":"exec","Version"`, 1),
		text + "x",
		"",
	} {
		if _, err := ParseSessionRequest([]byte(bad)); !errors.Is(err, ErrRequest) {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := ParseSessionRequest([]byte(" " + text + "\n")); err != nil {
		t.Errorf("whitespace refused: %v", err)
	}
}

func TestSessionRequestAccess(t *testing.T) {
	for _, access := range []string{"", "admin", "Read", "write ", "rw"} {
		r := validSession()
		r.Access = access
		if err := r.Validate(); !errors.Is(err, ErrRequest) {
			t.Errorf("access %q accepted: %v", access, err)
		}
	}
	for _, access := range []string{"write", "read"} {
		for _, mode := range []string{"exec", "shell", "sftp"} {
			r := validSession()
			r.Access, r.Mode = access, mode
			if mode == "exec" {
				r.Command = "git log -1"
			}
			raw, err := r.Bytes()
			if err != nil {
				t.Fatalf("%s %s: %v", access, mode, err)
			}
			if parsed, err := ParseSessionRequest(raw); err != nil || parsed != r {
				t.Fatalf("%s %s round trip: %v", access, mode, err)
			}
		}
	}
}

func TestSessionV1FrameRefused(t *testing.T) {
	if SessionVersion != "superbench.payload-session.v2" {
		t.Fatalf("session version %q", SessionVersion)
	}
	// A canonical v1 frame, as an M1 benchd writes it: no Access field.
	v1 := `{"Version":"superbench.payload-session.v1","Key":"example","LayoutID":"` + strings.Repeat("a", 32) + `","PolicyDigest":"` + strings.Repeat("b", 64) + `","Scope":{"ID":"` + strings.Repeat("c", 32) + `","HostID":"` + strings.Repeat("d", 64) + `","BootID":"01234567-89ab-cdef-0123-456789abcdef"},"Mode":"shell","Command":"","Term":""}`
	if _, err := ParseSessionRequest([]byte(v1)); !errors.Is(err, ErrRequest) {
		t.Fatalf("v1 frame accepted: %v", err)
	}
	// v1 with an Access field, and v2 without one, refuse too.
	for _, bad := range []string{strings.Replace(v1, `"Term":""}`, `"Term":"","Access":"write"}`, 1), strings.Replace(v1, "payload-session.v1", "payload-session.v2", 1)} {
		if _, err := ParseSessionRequest([]byte(bad)); !errors.Is(err, ErrRequest) {
			t.Fatalf("accepted %s", bad)
		}
	}
	r := validSession()
	r.Version = "superbench.payload-session.v1"
	if err := r.Validate(); !errors.Is(err, ErrRequest) {
		t.Fatalf("v1 version validated: %v", err)
	}
}

func TestSessionRequestGitIdentity(t *testing.T) {
	who := gitident.Identity{AuthorName: "Fix Agent", AuthorEmail: "fix-agent@agents.example", CommitterName: "Fix Agent", CommitterEmail: "fix-agent@agents.example"}
	for name, c := range map[string]struct {
		edit func(*SessionRequest)
		ok   bool
	}{
		"shell":       {func(r *SessionRequest) { r.Git = who }, true},
		"exec":        {func(r *SessionRequest) { r.Mode, r.Command, r.Git = "exec", "git commit", who }, true},
		"author only": {func(r *SessionRequest) { r.Git = gitident.Identity{AuthorName: "Fix Agent"} }, true},
		"at limit":    {func(r *SessionRequest) { r.Git = gitident.Identity{AuthorName: strings.Repeat("a", gitident.MaxValue)} }, true},
		"sftp":        {func(r *SessionRequest) { r.Mode, r.Git = "sftp", who }, false},
		"watcher":     {func(r *SessionRequest) { r.Access, r.Git = "read", who }, false},
		"over limit": {func(r *SessionRequest) {
			r.Git = gitident.Identity{AuthorName: strings.Repeat("a", gitident.MaxValue+1)}
		}, false},
		"angle":         {func(r *SessionRequest) { r.Git = gitident.Identity{AuthorEmail: "<x@y>"} }, false},
		"newline":       {func(r *SessionRequest) { r.Git = gitident.Identity{CommitterName: "a\nb"} }, false},
		"padded":        {func(r *SessionRequest) { r.Git = gitident.Identity{CommitterEmail: "x@y "} }, false},
		"invalid UTF-8": {func(r *SessionRequest) { r.Git = gitident.Identity{AuthorName: "a\xffb"} }, false},
		"C1 control":    {func(r *SessionRequest) { r.Git = gitident.Identity{AuthorName: "a\u0085b"} }, false},
	} {
		r := validSession()
		c.edit(&r)
		raw, err := r.Bytes()
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !c.ok {
			continue
		}
		if parsed, err := ParseSessionRequest(raw); err != nil || parsed != r {
			t.Errorf("%s round trip: %v", name, err)
		}
	}
	// A frame without an identity is byte-for-byte the one before identities existed.
	raw, err := validSession().Bytes()
	if err != nil || strings.Contains(string(raw), "Git") {
		t.Fatalf("frame without identity: %s %v", raw, err)
	}
}
