package relay.branches

import data.relay.lib

# Files and directories that no push may change, from the root of the repository.
# GitHub runs the workflows in .github with the repository's secrets.
# A path is matched in its exact case, and where Git stores the file: what a
# symbolic link at a protected path points to is not protected.
protected := {".github"}

deny contains sprintf("changes %s, which is protected", [file.path]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	some file in input.files
	some path in protected
	lib.inside(file.path, path)
}
