package relay.lib

# file_name(path, id) is what a reason calls a file. Content that Git made by joining
# two edits has no path, only the id of the content.
file_name(path, _) := path if path != ""

file_name("", id) := id
