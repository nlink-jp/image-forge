package cli

import (
	"testing"

	"github.com/nlink-jp/image-forge/internal/profile"
)

func TestFlashAttnFor(t *testing.T) {
	needs := profile.Profile{FlashAttn: true}
	plain := profile.Profile{}
	cases := []struct {
		name                  string
		conf, flagSet, flagOn bool
		prof                  profile.Profile
		want, warn            bool
	}{
		{"config off", false, false, false, plain, false, false},
		{"config on", true, false, false, plain, true, false},
		{"flag overrides config", true, true, false, plain, false, false},
		{"model needs it", false, false, false, needs, true, false},
		{"model needs it, flag off", false, true, false, needs, true, true},
		{"model needs it, flag on", false, true, true, needs, true, false},
	}
	for _, c := range cases {
		on, w := flashAttnFor(c.conf, c.flagSet, c.flagOn, c.prof)
		if on != c.want || (w != "") != c.warn {
			t.Errorf("%s: got on=%v warning=%q", c.name, on, w)
		}
	}
}
