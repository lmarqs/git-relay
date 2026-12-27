---
description: Why git-relay runs the server's git and git-shell instead of implementing Git in Go.
audience: Whoever wants to replace the Git subprocesses with a Go library or a server of git-relay's own.
---
# git-relay runs system Git

The server's `git-shell`, `upload-pack` and `receive-pack` serve clients, and git-relay reads, fetches and pushes by
running `git`. It implements no part of the Git protocol.

## What forces it

- Vetting has to read a push as Git does, while its objects are still in quarantine. The `.github/` rule and the secret
  scan rest on `git log --diff-merges=remerge`, which shows where a merge differs from a clean merge of its parents. The
  `.github/` rule also turns rename detection off, so that a merge cannot carry a change into that directory unseen.
- A push must be refusable as a whole, before any of its refs moves.
- git-relay shares bare repositories and their locks with the Bash server, so that one repository can be switched and
  switched back.

## Options

- **A Git library in Go.** One process, typed errors, no output to parse. Vetting would be only as good as its copy of
  Git's merge and quarantine: where the two differ, vetting judges something other than what Git stores.
- **A server of git-relay's own that speaks the Git protocol.** It would decide on a push without a hook or a lock
  passed between processes. It would have to redo what `receive-pack` does: quarantine, a hook's say
  over the whole push before any ref moves, and atomic ref updates for a client that asks for them.
- **System Git** (chosen). `receive-pack` quarantines, runs the hook and updates the refs, gitleaks reads history
  through the same Git, and the repositories stay ones the Bash server can use.

## Consequences

- A server needs Git with `git-shell` and `--diff-merges=remerge`, and behaves as the installed version does.
- The rules run in a hook, a separate process. `serve` has to hand it the repository lock as an open file through
  `git-shell` and `receive-pack`, and to check before a push that the hook is its own, because Git takes every push
  where it finds no hook.
- Each call needs care that a library would not: an environment cleared of what could redirect Git, output parsed, and
  whole process groups stopped.
- The daemon runs Git over objects another user wrote, and has to keep that Git from following files that user could
  point anywhere.
- The remerge diff shows nothing for a merge of more than two parents, so vetting refuses such a merge.
- The program needs no dependency outside the Go standard library.
