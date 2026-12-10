# Security Policy

## Reporting Security Vulnerabilities

We take the security of Phishing Club seriously. If you discover a security vulnerability, please report it responsibly.

### How to Report

**DO NOT** create a public GitHub issue for security vulnerabilities.

Instead, please report security issues privately via email to:
**[security@phishing.club](mailto:security@phishing.club)**

### What to Include

When reporting a security vulnerability, please include:

- A clear description of the vulnerability
- Full reproduction
- Who can trigger it (unauthenticated, or which role) and exact steps to reproduce
- The impact, shown and not assumed
- Any suggested fixes or mitigations
- Your contact information for follow up questions

## What We Want Reported

We want reports of issues with direct, demonstrated impact, such as:

- SQL injection, unauthenticated or authenticated
- Authentication bypass: skipping login, MFA or SSO checks, forging or fixating a session, or an API key or token reaching beyond its scope
- Missing authorization, privilege escalation between roles, and IDOR

## Accepted Risks and Out of Scope

These are known and accepted. We do not fix them and reports about them are closed. Hardening we add in these areas, such as egress filtering, is not a guarantee.

- SSRF from the admin area. Admin users have server level trust.
- Anything an admin can do to the server. The admin is trusted.
- Code execution through the remote browser. Enabling it requires the admin to acknowledge they hold server admin privilege.
- CSRF without any demonstrated impact. Cookies are SameSite Strict.
- Email domain enumeration through the portal SSO discovery.
- Unauthenticated usernames in audit log entries of failed logins.

### Configuration

Some protections depend on correct configuration, and a report that needs the wrong configuration is out of scope.

- `ip_security.trusted_proxies` and `ip_security.trusted_ip_header`: set both. When only the proxies are set, common forwarding headers are read, and a proxy that passes one through from the client lets the client pick its own IP. Set `trusted_ip_header` to the header your proxy sets itself.

## Not Accepted as Reports

- Scanner output, missing headers or version banners with no demonstrated impact
- Theoretical issues with no reachable path
- Denial of service by sending large volumes of traffic
- Social engineering of maintainers or users

We do not pay compensation at the moment.
