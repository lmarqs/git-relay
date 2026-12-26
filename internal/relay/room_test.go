package relay

import (
	"maps"
	"testing"
)

func TestRoomFor(t *testing.T) {
	installed := map[string]string{"refs/heads/main": "m", "refs/heads/x": "x1", "refs/dolt/data": "d"}
	create := func(ref string) Update { return Update{Ref: ref, New: "new"} }
	move := func(ref, old string) Update { return Update{Ref: ref, Old: old, New: "new"} }
	tests := map[string]struct {
		updates []Update
		want    bool
	}{
		"a new branch": {[]Update{create("refs/heads/y")}, true},
		"a branch and a Dolt ref where they were": {[]Update{move("refs/heads/x", "x1"), move("refs/dolt/data", "d")}, true},
		"a branch beside a namesake's prefix":     {[]Update{create("refs/heads/mainly")}, true},
		"a ref that moved":                        {[]Update{move("refs/heads/x", "x0")}, false},
		"a ref that is gone":                      {[]Update{move("refs/heads/gone", "g")}, false},
		"a ref that now exists":                   {[]Update{create("refs/heads/x")}, false},
		"a branch below another":                  {[]Update{create("refs/heads/x/y")}, false},
		"a branch above others":                   {[]Update{create("refs/heads")}, false},
		"a Dolt ref below another":                {[]Update{create("refs/dolt/data/x")}, false},
		"the second of two":                       {[]Update{create("refs/heads/y"), create("refs/heads/main/z")}, false},
		"two that cannot exist together":          {[]Update{create("refs/dolt/a"), create("refs/dolt/a/b")}, false},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			before := maps.Clone(installed)
			if got := RoomFor(installed, test.updates); got != test.want {
				t.Errorf("RoomFor = %v, want %v", got, test.want)
			}
			if !maps.Equal(installed, before) {
				t.Errorf("RoomFor changed the installed refs to %v", installed)
			}
		})
	}
}
