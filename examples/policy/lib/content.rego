package relay.lib

# What branches/ and dolt/ both refuse: an edit here changes both.

# Files and directories that no push may change, from the root of the repository.
# GitHub runs the workflows in .github with the repository's secrets.
# A path is matched in its exact case, and where Git stores the file: what a
# symbolic link at a protected path points to is not protected.
protected := {".github"}

# A merge of more than two branches at once is hard to review. One that GitHub has
# already, as when a branch merges main, is not looked at again.
max_parents := 2
