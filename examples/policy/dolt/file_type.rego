package relay.dolt

import data.relay.lib

# A removed file has no type, nor has content that Git made by joining two edits.
deny contains sprintf("%s is a %s, and Dolt writes only regular files", [file.path, file.after.type]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	some file in input.files
	not file.after.type in {"file", ""}
}
