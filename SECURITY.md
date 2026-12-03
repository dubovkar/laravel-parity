# Security policy

parity sends real requests with real session cookies to the backends you configure. Anything that
could leak those credentials to another host, or make a run report a pass when responses differ, is
treated as a security issue.

## Reporting a vulnerability

Please **do not open a public issue**. Report it privately through
[GitHub Security Advisories](https://github.com/dubovkar/laravel-parity/security/advisories/new).

Include the affected version, a minimal reproduction, and the impact you observed. You will get an
acknowledgement within 3 working days.

## Supported versions

Until 1.0, only the latest minor release receives security fixes.
