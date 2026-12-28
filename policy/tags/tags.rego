package relay.tags

# A tag on GitHub often starts a release, so none is pushed there.
deny contains sprintf("%s: this policy lets nobody push tags to GitHub", [input.name]) if input.on_github

# Elsewhere, only your own keys push tags.
deny contains sprintf("%s: only user- keys push tags", [input.name]) if not startswith(input.actor, "user-")
