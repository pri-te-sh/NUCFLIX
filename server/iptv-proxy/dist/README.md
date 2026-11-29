# iptv-proxy: stream over TCP through the US home

The Fire Stick in India connects to this proxy over plain TCP. The proxy runs on
a mini PC at the US home and fetches from the IPTV provider using the home's
IP, which the provider accepts. Tailscale is not involved in the video path.

In the 28 Nov test, one TCP connection from India to the home reached 11.2 Mbps,
against 4.7 Mbps falling to 2.4 Mbps through Tailscale.

```
Fire Stick (India) --TCP--> <home-ip>:47080 --> mini PC proxy --> IPTV provider
```

What it does:
- **Redirects:** follows them itself, so the Fire Stick never contacts a stream
  server directly from India, which would trigger the 456 region block.
- **Seeking:** passes `Range` through.
- **Live TV:** rewrites HLS playlists, M3U lists and the `player_api.php`
  login response so every URL points back at the proxy.
- **Catalogues:** gzips the big JSON lists on the way to India.
- **Privacy:** never sends the India IP to the provider (no `X-Forwarded-For`).
- **Access:** any device that sends the username and password of an allowed IPTV
  line can stream, from any network: phone on mobile data, India, anywhere. Xtream
  apps already put the login in every request, so the apps need no change.
  - The allowed login is typed on the mini PC during install and stored only as a
    salted hash (`C:\ProgramData\iptv-proxy\logins.txt`, readable by admins only).
  - Live TV segments on the provider's other servers get signed links that expire
    after 12 hours.
  - Ten wrong logins in ten minutes locks that address out for an hour (`429`).
  - A wrong or missing login gets `401`. The home network and Tailscale are allowed
    even without a login.
- **Logs:** credentials are masked in the log.
- **Dashboard:** `/_ui/` has a speed test, live traffic and recent requests for
  debugging. See section 6.

`<home-ip>` is the US home's public IP address and `<provider-host>` is the IPTV
provider's server. Keep both out of this public repo.

## 1. Install on the mini PC

1. Copy this folder to the mini PC. Put the provider's base URL (for example
   `http://<provider-host>`) on one line in `upstream.txt` next to `install.ps1`;
   git ignores that file. Or pass `-Upstream` instead.
2. Open **PowerShell as administrator** in that folder and run:

   ```powershell
   powershell -ExecutionPolicy Bypass -File .\install.ps1
   ```

3. It installs to `C:\ProgramData\iptv-proxy`, starts at boot as SYSTEM, restarts
   if it stops, and opens TCP 47080 in Windows Firewall. The first time, it asks for
   the IPTV username and password to allow. It ends by printing:

   ```
   iptv-proxy 1.4.0 ok
   your address: 127.0.0.1
   upstream: http://<provider-host>
   ```

If Windows Defender or SmartScreen flags the .exe, it is a false positive. Go
programs are often flagged. The source is `main.go` in the parent folder.

## 2. Router: forward TCP 47080 to the mini PC

In the router's port-forwarding (NAT) settings, forward external TCP `47080` to TCP
`47080` on the mini PC. If the mini PC has both Ethernet and Wi-Fi, pick the Ethernet
entry. Give the mini PC a fixed LAN address (a DHCP reservation) so the forward keeps
working.

## 3. Test from India

From a computer or browser on the remote network:

```
curl.exe http://<home-ip>:47080/_status
```

It should print `iptv-proxy 1.4.0 ok`, followed by your own address. `/_status` is
open to everyone, so this only proves the connection; streaming still needs the login.

- **The player reports `401`:** the username or password doesn't match the login
  saved during install. Re-run `install.ps1 -SetLogin`.
- **`429`:** too many wrong logins from that address. Wait an hour, or restart the
  task on the mini PC.
- **Timeout:** check the router forward and that `install.ps1` reported OK.

## 4. Point the player at the proxy

**Important:** the stream must **not** go through Tailscale, or it will be back on
the slow UDP tunnel. On the Fire Stick, do one of these:

- Turn off the Tailscale exit node, or
- In Tailscale, exclude the player app (NucFlix / IPTV Smarters / VLC) from the VPN.

In the player, change only the server address:

| Field | Value |
|---|---|
| Server / URL | `http://<home-ip>:47080` |
| Username / password | unchanged |

Movies use `/movie/<user>/<pass>/<id>.<ext>` and live TV uses
`/live/<user>/<pass>/<id>.ts|.m3u8`. Both now go to the proxy, which keeps the
same paths.

## 5. Changing settings

Re-run `install.ps1` with parameters. For example:

```powershell
# Replace the allowed IPTV login, or add a second line
.\install.ps1 -SetLogin
.\install.ps1 -AddLogin

# Also allow a network WITHOUT a login
.\install.ps1 -Allow "203.0.113.0/24,100.64.0.0/10,fd7a:115c:a1e0::/48,192.168.0.0/16,127.0.0.0/8"

# Add a secret prefix that works from any IP: server URL becomes http://<home-ip>:47080/<secret>
.\install.ps1 -Token <secret>
```

Re-running `install.ps1` with no options keeps the saved login. The token
prefix only works in apps that keep the path from the server URL.

## 6. Dashboard: speed test and debugging

Open `http://<home-ip>:47080/_ui/` in a browser (on the mini PC itself:
`http://localhost:47080/_ui/`). From the home network or Tailscale it opens
directly. From anywhere else the browser asks for a username and password: use the
IPTV line's login, the same one the players use.

- **Speed test:** measures both legs of a stream's path.
  - This device ⇄ mini PC: latency, download over 1 and 4 connections, upload.
    A video stream uses one connection, so the 1-connection figure is what a movie
    gets. If 4 connections are much faster, distance or packet loss is the limit.
  - Mini PC ⇄ provider: downloads up to 8 seconds of the most recently played movie,
    following the provider's redirects as a player would. If nothing has played yet,
    it picks a movie from the catalogue using your dashboard login.
  - The verdict says which leg is slower and what quality should play.
  - Run it from the Fire Stick's network with Tailscale off. On the home network it
    measures the home LAN, not India.
- **Checks:** whether the provider is reachable or blocking the home IP, whether the
  home IP has changed (the player URL then needs updating), recent failures,
  refused logins, and locked-out addresses with an **Unlock now** button.
- **Live traffic:** Mbps to players and from the provider over the last 5 minutes.
- **Playing now:** every open stream with its current and average speed and what it
  is waiting on. Orange is the provider and blue is the player's connection. For
  movies, mostly blue means the viewer's internet is the limit. Live TV arrives in
  real time, so orange is normal; blue above about 30% means the connection can't
  keep up.
- **Recent requests:** the last 200 requests, with result, size, speed and notes
  such as `wrong login`, `provider unreachable` or `stream broke`. Use the
  **Problems** filter to see only failures.

The dashboard shows credential-masked paths only. To turn it off, add `-ui=false`
to the task's arguments.

## Maintenance

- **Log:** `C:\ProgramData\iptv-proxy\iptv-proxy.log`. It has one line per
  request, with status, bytes and time. When it passes 20 MB it is rotated on the
  next start.
- **Stop or start:**

  ```powershell
  Stop-ScheduledTask iptv-proxy
  ```

  ```powershell
  Start-ScheduledTask iptv-proxy
  ```

- **Remove:**

  ```powershell
  powershell -ExecutionPolicy Bypass -File .\uninstall.ps1
  ```

- **If the ISP changes the home IP**, update the server URL in the player. Check the
  current IP from the mini PC with:

  ```powershell
  (Invoke-WebRequest -UseBasicParsing https://ifconfig.me/ip).Content
  ```

- **Plain HTTP:** the provider already uses plain HTTP, so credentials travel
  unencrypted with or without the proxy. The proxy does not make that worse.

## 7. NucFlix in a browser

The proxy also serves the NucFlix web app at `http://<home-ip>:47080/` (it redirects to `/app/`).

- **Sign-in:** like the Fire TV.
  - The page shows a code, and the household owner approves it in the NucFlix phone app (**Account › Pair a TV**).
  - Or use "Sign in with phone", or the account's email and password.
- **After sign-in:** the same profiles (PIN, kids), My List and Continue Watching as the other apps.
- **How the login is handled:**
  - The browser hands the line's login to the proxy once, in a request body. The proxy checks it against
    `logins.txt` and keeps it in memory only, then gives the browser a session cookie.
  - Catalogue, playback and live-TV links never contain the login. Playlist links are encrypted, tied to the
    session, and expire after 12 hours.
- **Access:** the web routes (`/api/`, `/play/`, `/_e/`) need that session even from the home network. The
  apps' usual Xtream paths are unchanged.
- **Formats:**
  - Live TV plays everywhere (HLS).
  - Movies play when the browser can decode them: MP4 always; MKV in Chrome/Edge, and only if the audio isn't
    Dolby/DTS.
  - Anything else: the page says to use the NucFlix app.
- **Updating the web app only:** run with `-web-dir <folder>` to serve a folder instead of the copy built into
  the program. `-webapp=false` turns the web app off.
- **Building:** `./build.sh` on the Mac builds `web/`, embeds it, runs the tests, and writes both exes to `dist/`.

## 8. HTTPS on your own domain name

The proxy can also serve HTTPS for one name, such as `nucflix.example.com`, with a free
Let's Encrypt certificate that it gets and renews by itself. Browsers then show the app
as secure, and the line's login travels encrypted between the browser and the home.

1. **DNS:** add an `A` record for the name pointing at `<home-ip>`. Anyone who looks the
   name up can see that IP.
2. **Router:** forward external TCP `443` to TCP `443` on the mini PC, the same way as
   `47080` in section 2.
3. **Install:** re-run the installer with the name:

   ```powershell
   .\install.ps1 -Domain nucflix.example.com
   ```

   It opens TCP 443 in Windows Firewall, keeps the certificate in
   `C:\ProgramData\iptv-proxy\certs` (admins only) and remembers the name for later runs.
   `-Domain none` turns HTTPS off again.
4. **Check:** the log shows `TLS certificate for <name> ready` within a minute. If it
   says `not ready`, the name doesn't point at the home yet, or 443 isn't forwarded.

Plain-HTTP visits to the web app by that name move to HTTPS automatically. Port `47080`
keeps working for the apps. Xtream apps may also use `https://<name>` as the server
address.

From inside the home network the name may connect slowly or not at all, because some
routers handle traffic to their own public IP badly. Test from outside the home.
