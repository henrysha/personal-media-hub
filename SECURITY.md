# Security Policy

## Threat Model & Deployment Posture

Personal Media Hub is designed as a **single-household, local-first application** intended to run on loopback (`127.0.0.1`) or behind an authenticated HTTPS reverse proxy on a private LAN or private VPN (such as a WireGuard/Tailscale tailnet).

**Do not expose `mediahub` directly to the public internet.**

Key security assumptions and built-in guardrails:

- **Loopback by default**: `mediahub serve` binds to `127.0.0.1:8080` by default and refuses to start without a 32+ byte `AUTH_SECRET` and a valid Argon2id PHC `HOUSEHOLD_PASSWORD_HASH`.
- **Explicit proxy boundary**: Binding to a non-loopback address is rejected unless an `https://` `APP_ORIGIN` and explicit `TRUSTED_PROXIES` CIDR list are configured. Never enable router port forwarding or public ingress (such as Tailscale Funnel) to this service.
- **Transport security**: Use HTTPS (via Caddy with an internal CA / DNS-01 or Tailscale Serve) whenever accessing the app across a LAN or VPN so session cookies (`__Host-mediahub_session`, `HttpOnly`, `Secure`, `SameSite=Lax`) and household credentials are protected in transit. See [docs/lan-vpn-deployment.md](docs/lan-vpn-deployment.md).
- **Local secrets & data**: Keep `.env` at mode `0600` and protect `./data/` (which contains the SQLite database, backups, and optional browser session data). Never commit `.env` or `./data/` to version control.
- **Household profiles**: Optional per-profile PINs provide lightweight household separation within a signed-in household session and are not a substitute for network isolation or multi-tenant access control.

## Supported Versions

Security fixes are applied to the latest `main` branch.

## Reporting a Vulnerability

Please **do not** open a public GitHub issue for security vulnerabilities.

Instead, report vulnerabilities privately using **GitHub Private Vulnerability Reporting**:

1. Navigate to the repository's **Security** tab on GitHub.
2. Select **Advisories** → **Report a vulnerability**.
3. Include a clear description of the issue, reproduction steps or proof of concept, and the affected component(s).

You can expect an acknowledgment within a few days and coordinated disclosure once a fix is ready.
