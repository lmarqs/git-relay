package relay.dolt

import data.relay.lib

# The files that Dolt keeps in a Git repository: its manifest, and tables named by a
# hash. Dolt splits a large table into a directory of numbered parts. This keeps plain
# commits out, not content: anyone can give a file such a name.
written_by_dolt := `^(manifest|[0-9a-v]{32}(\.darc)?(\.records|\.tail)?(/[0-9]{4,})?)$`

# A removal is accepted: Dolt removes every file that its manifest does not name.
# Content that Git made by joining two edits has no path.
deny contains sprintf("%s is not a file that Dolt writes", [file.path]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	some file in input.files
	file.path != ""
	file.after.type != ""
	not regex.match(written_by_dolt, file.path)
}
