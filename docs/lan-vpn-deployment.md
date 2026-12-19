# Private HTTPS on a LAN or VPN

Use one HTTPS origin for your browsers and installed PWAs. Keep the Go listener on loopback and allow access to the proxy only on your trusted LAN or VPN. Keep TCP 8080 off the network, avoid router port forwarding, and leave Tailscale Funnel disabled.

## Configure Media Hub

Build with `make build`. Set up `AUTH_SECRET` and `HOUSEHOLD_PASSWORD_HASH`. Put the following network settings in the same environment file. [Media Hub configuration](../README.md#configuration--local-data)

```dotenv
APP_HOST=127.0.0.1
APP_PORT=8080
APP_ORIGIN=https://media.home.arpa
TRUSTED_PROXIES=127.0.0.1/32
```

Set `APP_ORIGIN` to the exact browser origin for the option below. Include the port if it differs from 443 and omit the trailing slash. Start or restart `mediahub` after any change.

```sh
set -a
. ./.env
set +a
./bin/mediahub serve
```

The examples use IPv4 loopback. For an IPv6 loopback upstream, use `APP_HOST=::1`, `TRUSTED_PROXIES=::1/128`, and `[::1]:8080` in the Caddy upstream. If the proxy must run separately, bind Go to a private backend interface and restrict TCP 8080 to the proxy at the firewall. Set `TRUSTED_PROXIES` to the proxy's actual backend-facing address (such as `10.0.2.15/32`) or a CIDR reserved exclusively for proxies. Client addresses belong outside that range.

## Option 1. Caddy with an internal CA

1. Point `media.home.arpa` to the host's LAN or VPN IP in your private DNS. Replace the hostname in both the Caddyfile and `APP_ORIGIN` if you choose a different name.
2. Set `MEDIAHUB_PROXY_IP` to that local interface IP and configure your firewall to allow TCP 443 only from your trusted network. Validate and run the [internal CA sample](deploy/Caddyfile.internal) with these commands.

   ```sh
   export MEDIAHUB_PROXY_IP=192.168.1.20
   caddy validate --config docs/deploy/Caddyfile.internal --adapter caddyfile
   caddy run --config docs/deploy/Caddyfile.internal --adapter caddyfile
   ```

3. Install Caddy's **public root certificate** on every client that will use the app. With Caddy's default file storage, the certificate is `pki/authorities/local/root.crt` inside Caddy's data directory. Use `caddy environ` as the Caddy service account to find `caddy.AppDataDir`. Transfer the certificate securely and verify its fingerprint before installing it. Keep Caddy's private CA keys on the host. On iPhone and iPad, install the certificate profile and enable full trust under **Settings → General → About → Certificate Trust Settings**. [Caddy local HTTPS](https://caddyserver.com/docs/automatic-https#local-https) · [Apple certificate trust instructions](https://support.apple.com/en-us/102390)

## Option 2. Caddy with DNS-01 and a public CA

1. Choose a hostname in a domain you control, for example `media.example.com`. Set up private DNS so clients resolve it to the LAN or VPN interface, and set `APP_ORIGIN=https://media.example.com`. The CA checks a public DNS TXT record, so no inbound public HTTP or HTTPS listener is needed.
2. The [Caddyfile.dns01](deploy/Caddyfile.dns01) example uses Cloudflare. Install a Caddy build containing `dns.providers.cloudflare` and verify it with `caddy list-modules`. Use a Cloudflare token scoped to the single zone with **Zone:DNS:Edit** and **Zone:Zone:Read**. Pass `CLOUDFLARE_API_TOKEN` to Caddy from your service's secret configuration or shell environment. [Cloudflare DNS module](https://github.com/caddy-dns/cloudflare)
3. Edit the hostname in the sample before running these commands.

   ```sh
   export MEDIAHUB_PROXY_IP=192.168.1.20
   caddy validate --config docs/deploy/Caddyfile.dns01 --adapter caddyfile
   caddy run --config docs/deploy/Caddyfile.dns01 --adapter caddyfile
   ```

The client trusts the resulting public-CA certificate. Keep the firewall restricted to your private network. Public certificates can disclose the hostname in certificate transparency logs.

## Option 3. Tailscale Serve

Enable MagicDNS and HTTPS certificates in your tailnet, and allow authorized household devices to reach the Media Hub node on TCP 443 through your tailnet policy. The following commands configure HTTPS Serve at the root on the node that runs Go.

```sh
tailscale serve --bg --https=443 http://127.0.0.1:8080
tailscale serve status
```

Copy the `https://<node>.<tailnet>.ts.net` origin shown by Serve into `APP_ORIGIN`, keep `TRUSTED_PROXIES=127.0.0.1/32`, and restart Media Hub. Devices must connect to the tailnet to reach the host. To disable the mapping, run `tailscale serve --https=443 off`. [Tailscale Serve reference](https://tailscale.com/docs/reference/tailscale-cli/serve)

Alternatively, if you prefer a dedicated service hostname independent of the underlying host's machine name, you can expose Media Hub as a **Tailscale Service** (for example `svc:mediahub`). See [Tailscale Services getting started](https://tailscale.com/docs/features/tailscale-services#get-started):

1. Create the Service (`svc:mediahub`) in the Tailscale admin console and ensure the host is tagged on a supported Tailscale client.
2. Advertise the local listener to create the pending Service host advertisement:

   ```sh
   tailscale serve --service=svc:mediahub --https=443 http://127.0.0.1:8080
   ```

3. [Approve the Service host](https://tailscale.com/docs/features/tailscale-services#step-3-approve-a-service-host) in the Tailscale admin console (unless auto-approved by your tailnet policy).

Set `APP_ORIGIN=https://mediahub.<tailnet>.ts.net` (matching the service's MagicDNS hostname), keep `TRUSTED_PROXIES=127.0.0.1/32`, and restart Media Hub.

## Verify the proxy and install on iPhone or iPad

- Open `https://<your-host>/api/health` from a client. Check for a trusted certificate and a JSON response. The application origin must match the browser URL for Host and Origin validation.
- The proxy terminates TLS and forwards the browser's Host and Origin. Caddy replaces client-supplied `X-Forwarded-For` and `X-Forwarded-Proto` with the actual client IP and scheme by default. HTTPS Tailscale Serve supplies those values from the tailnet connection. Media Hub reads forwarded IPs only from trusted backend peers, walking the chain from right to left to find the client for per-IP login rate limits. The configured HTTPS `APP_ORIGIN` selects secure cookies independently of any supplied `X-Forwarded-Proto`. [Caddy reverse proxy headers](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy#defaults) · [Tailscale Serve proxy implementation](https://github.com/tailscale/tailscale/blob/main/ipn/ipnlocal/serve.go)
- Sign in and check the login response in browser developer tools. Expect `Set-Cookie: __Host-mediahub_session=…; Path=/; HttpOnly; Secure; SameSite=Lax` with no `Domain` attribute.
- In Safari, open the app over the trusted HTTPS origin. From Share, choose **Add to Home Screen**, enable **Open as Web App** if shown, and tap **Add**. Launch it from the Home Screen, sign in if prompted, select a profile, and visit the Home, Library (including any watchlist tabs or pages you need), and Subscriptions views while connected. [Apple iPhone web app instructions](https://support.apple.com/guide/iphone/bookmark-a-website-iph42ab2f3a7/ios)
- Stop Media Hub or let the host sleep, then reopen the Home Screen app. The static shell comes from Workbox and previously loaded views come from this origin's IndexedDB cache. The **Offline / Read-only mode** banner remains visible until the host responds. Changes require a live connection and cached views are revalidated when the host returns. A confirmed sign-out or server session revocation clears local offline data, so sign in and revisit the views to prepare the device for offline browsing.
