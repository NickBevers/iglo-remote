# Working on iglo-remote

Use plain words and short sentences. Avoid em dashes, en dashes and spaced
hyphens as punctuation. Apply this to comments, docs and commit messages.

Use Conventional Commits. Write `type(scope): what changed` and explain why
in the body.

Iglo-OS pins the remote encoder protocol and the worker API. Treat both as
contracts. Update their fixtures and tests with any change. Coordinate the
Iglo-OS update before releasing a breaking change.
