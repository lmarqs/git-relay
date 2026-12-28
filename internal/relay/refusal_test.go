package relay

import "testing"

func TestRefusal(t *testing.T) {
	for name, c := range map[string]struct{ operation, subject, why, want string }{
		"one line": {"push", "o/r", "takes pushes only through git-serve",
			"push refused: o/r: takes pushes only through git-serve"},
		"several lines": {"fetch", "o/r", "cannot lock ref:\n\nremove the file\r\nto continue",
			"fetch refused: o/r: cannot lock ref:  remove the file  to continue"},
		"a phrase of bd's": {"push", "o/behind", "fetch first,\nstale\ninfo",
			"push refused: o/b-ehind: f-etch first, s-tale info"},
		"no subject": {"push", "", "cannot open the repository", "push refused: cannot open the repository"},
	} {
		if got := Refusal(c.operation, c.subject, c.why); got != c.want {
			t.Errorf("%s: Refusal = %q, want %q", name, got, c.want)
		}
	}
}
