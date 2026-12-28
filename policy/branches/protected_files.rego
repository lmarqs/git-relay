package relay.branches

import data.relay.lib

# Files and directories that no push may change, from the root of the repository.
# GitHub runs the workflows in .github with the repository's secrets.
protected := {".github"}

deny contains sprintf("%s: changes %s, which is protected", [input.name, file.path]) if {
	not lib.unrestricted(input.actor, input.on_github)
	some file in input.files
	some path in protected
	lib.inside(file.path, path)
}
