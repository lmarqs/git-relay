package relay.tags

# A tag on GitHub often starts a release, so none is pushed there.
deny contains "this policy lets nobody push tags to GitHub" if input.remote.host != ""

# Elsewhere, only your own keys push tags.
deny contains "only user- keys push tags" if not startswith(input.actor.name, "user-")
