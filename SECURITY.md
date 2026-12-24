# Security policy

## Supported versions

Folksonic has no releases yet. Only the `main` branch is supported: a security
fix lands there, and users run a build of `main`. Once releases exist, this
section will list which ones get fixes.

## Reporting a vulnerability

Please do not open a public issue for a security problem. Report it privately
through GitHub: open the repository's **Security** tab and choose **Report a
vulnerability**. That creates a private advisory that only the maintainer can
see.

Include, if you can:

- the version or commit you tested (`git rev-parse HEAD`),
- the steps to reproduce, or a proof of concept,
- what an attacker could do with it, and what they would need first (an
  account, a network position, a config setting),
- any logs or responses, with secrets removed (API keys, passwords, session
  tokens, invitation codes).

The maintainer works on this project in their spare time. A report gets a reply
as soon as possible; there is no fixed response time. Once a fix is ready, the
advisory is published with credit to the reporter, unless they ask otherwise.

## Scope

In scope: the server in this repository. That covers sign-in and sessions, API
keys, device pairing and device grants, passkeys and single sign-on, signed
stream links, the Subsonic and `/api` endpoints, file access under
`music_dirs` and `covers_dir`, and the web pages.

Out of scope:

- the optional analysis tools (ffmpeg, folksentia) and their own bugs,
- the Subsonic clients that talk to the server,
- problems that need a deployment the README tells you not to use, such as
  `require_https = false` on an untrusted network, or a password in a
  shared config file with loose permissions (the server warns about that),
- denial of service by sheer traffic volume; rate limits are in the README and
  reports about a limit that does not hold are in scope.

## Handling of secrets

The README's "Hashing and secret storage" section describes how each kind of
secret is stored: passwords with argon2id, random tokens with SHA-256, and the
device-code key that is kept apart from the database. A finding that a secret
is stored in a way that contradicts that section is in scope.
