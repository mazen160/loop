# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately through [GitHub security advisories](https://github.com/mazen160/loop/security/advisories/new), not in public issues.

Include the Loop version (`loop version`), your OS, and steps to reproduce. You should get a reply within a few days. Once a fix ships, the advisory is published with credit to you unless you'd rather stay anonymous.

## Supported versions

Security fixes go into the latest release.

## Scope

Loop runs commands you define, as your own user. Some examples of what counts:

- Another local user getting Loop to run commands, or reading your job files, history or output.
- Loop leaking secrets that it promises to redact, such as in `loop env` output.
- The service files or state Loop writes being readable or writable by others.

A job you wrote doing something harmful is not a Loop vulnerability.
