package relay.lib_test

import data.relay.lib

test_inside if {
	every file in ["a/b", "a/b/c", "a/b/c/d", "a"] {
		lib.inside(file, "a/b")
		lib.inside(file, "/a/b/")
	}
}

test_outside if {
	every file in ["a/bc", "a/c", "b", "x/a/b", "A/b"] {
		not lib.inside(file, "a/b")
	}
}
