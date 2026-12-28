package relay.branches

import data.relay.lib

# lib/content.rego lists the protected paths.
deny contains sprintf("changes %s, which is protected", [file.path]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	some file in input.files
	some path in lib.protected
	lib.inside(file.path, path)
}
