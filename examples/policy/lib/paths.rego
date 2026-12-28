package relay.lib

# inside(file, dir) is true for dir itself and for everything below it.
inside(file, dir) if file == trim(dir, "/")

inside(file, dir) if startswith(file, concat("", [trim(dir, "/"), "/"]))

# Also for a file where a parent of dir was: a link there replaces dir.
inside(file, dir) if startswith(trim(dir, "/"), concat("", [file, "/"]))
