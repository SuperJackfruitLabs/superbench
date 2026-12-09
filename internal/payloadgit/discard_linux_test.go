//go:build linux

package payloadgit

import (
	"context"
	"errors"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitcontrol"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitpolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/serviceidentity"
)

// The discard route runs only its fixed vectors. Every other argv, or an
// allowed argv with other input, is a policy refusal before any authority;
// the allowed ones reach the separate authority refusal instead.
func TestDiscardRouteAcceptsOnlyItsFixedVectors(t *testing.T) {
	c := strings.Repeat("c", 40)
	held := &model.Bench{Workspace: &model.Workspace{}, Lease: &model.Lease{Holder: "worker", Token: strings.Repeat("a", 32), StopRequested: true}}
	if _, err := Discard(serviceidentity.Authority{}, held, "api", c); !errors.Is(err, ErrRefused) {
		t.Fatalf("discard route bound without installed authority: %v", err)
	}
	route := Route{discard: c}
	tree := strings.Repeat("e", 40)
	allowed := []struct {
		args  []string
		input string
	}{
		{[]string{"status", "--porcelain=v1", "-z", "--untracked-files=all"}, ""},
		{[]string{"rev-parse", "--verify", "HEAD^{commit}"}, ""},
		{[]string{"write-tree"}, ""},
		{[]string{"add", "-A"}, ""},
		{[]string{"read-tree", tree}, ""},
		{[]string{"pack-objects", "--revs", "--stdout"}, tree + "\n" + tree + "\n--not\n" + c + "\n"},
		{[]string{"reset", "--hard", c}, ""},
		{[]string{"clean", "-fd"}, ""},
	}
	for _, v := range allowed {
		if _, err := route.Execute(context.Background(), gitcontrol.Runner{}, v.args, []byte(v.input), 1<<10, 1024); !errors.Is(err, ErrRefused) || errors.Is(err, gitpolicy.ErrPolicy) {
			t.Fatalf("discard vector %q did not reach the separate authority refusal: %v", v.args, err)
		}
	}
	refused := []struct {
		args  []string
		input string
	}{
		{[]string{"reset", "--hard", strings.Repeat("d", 40)}, ""},
		{[]string{"reset", "--hard", c, "--", "."}, ""},
		{[]string{"reset", "--hard", "HEAD"}, ""},
		{[]string{"reset", "--hard", strings.ToUpper(c)}, ""},
		{[]string{"clean", "-fdx"}, ""},
		{[]string{"clean", "-ffd"}, ""},
		{[]string{"clean", "-fd", "--", "src"}, ""},
		{[]string{"read-tree", "-u", "--reset", tree}, ""},
		{[]string{"read-tree", "HEAD"}, ""},
		{[]string{"add", "-A", "--", "src"}, ""},
		{[]string{"add", "-A"}, "input"},
		{[]string{"pack-objects", "--revs", "--stdout"}, "--all\n--not\n" + c + "\n"},
		{[]string{"pack-objects", "--revs", "--stdout"}, tree + "\n--not\n" + tree + "\n"},
		{[]string{"pack-objects", "--revs", "--stdout"}, tree + "\n"},
		{[]string{"pack-objects", "--stdout"}, tree + "\n--not\n" + c + "\n"},
		{[]string{"status", "--porcelain", "--untracked-files=all"}, ""},
		{[]string{"commit", "-m", "x"}, ""},
		{[]string{"checkout", "--", "."}, ""},
		{[]string{"bundle", "create", "-", "HEAD"}, ""},
		{[]string{"stash", "push", "-u"}, ""},
	}
	for _, v := range refused {
		if _, err := route.Execute(context.Background(), gitcontrol.Runner{}, v.args, []byte(v.input), 1<<10, 1024); !errors.Is(err, gitpolicy.ErrPolicy) {
			t.Fatalf("discard route accepted %q with %q: %v", v.args, v.input, err)
		}
	}
}

// The owner route used for export still refuses a fenced lease: only the
// discard route accepts one.
func TestOwnerRouteStillRefusesFencedLease(t *testing.T) {
	fenced := &model.Bench{Workspace: &model.Workspace{}, Lease: &model.Lease{Holder: "worker", Token: strings.Repeat("a", 32), StopRequested: true}}
	if _, err := New(serviceidentity.Authority{}, fenced, "api"); !errors.Is(err, ErrRefused) {
		t.Fatalf("owner route bound a fenced lease: %v", err)
	}
}
