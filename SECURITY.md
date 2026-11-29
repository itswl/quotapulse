# Security policy

QuotaPulse holds credentials for the platforms it reads (API keys, account
tokens) and for the channels it notifies through, and it is usually reachable
on a network. Reports about how any of that could be exposed are welcome.
Problems in a third-party provider or in a dependency belong upstream, where
they get fixed for everyone.

## Supported versions

Only the newest release receives fixes. Run the latest `1.x` before reporting
— with Docker Compose, `docker compose pull && docker compose up -d` brings
it — and say which version you are on when you do.

## Reporting a vulnerability

Use GitHub's private vulnerability reporting: the repository's **Security**
tab, then **Report a vulnerability**. Please don't open a public issue for
something that could be exploited, so that there is time to fix it first.

Reports are answered within a few days. When a fix is warranted it ships in a
patch release, and the reporter is named in the release notes unless they
would rather not be.
