# cloudflare-ddns

Keeps DNS records at Cloudflare pointed at your public IP address.

## Quick start

You need a domain whose DNS is managed by Cloudflare.

**1. Get the program** for your system from the [releases](https://github.com/Foib/cloudflare-ddns/releases), or [build it](#building). Rename it to `cloudflare-ddns` (`cloudflare-ddns.exe` on Windows). The programs are not signed, so Windows and macOS may ask for confirmation on first start. On Linux and macOS, make it executable:

```sh
chmod +x cloudflare-ddns
```

**2. Set it up.** This asks for an [API token](#api-token) and the name to update. It doesn't change anything at Cloudflare.

```sh
cloudflare-ddns setup
```

**3. Check it.** The second command shows what would be changed.

```sh
cloudflare-ddns check
cloudflare-ddns once -dry-run
```

**4. Update your record.**

```sh
cloudflare-ddns once
```

**5. Keep it up to date** by [running it in the background](#running-in-the-background).

## API token

Create one at <https://dash.cloudflare.com/profile/api-tokens> ("Create Custom Token") with:

| | |
|---|---|
| Permissions | Zone / DNS / Edit, and Zone / Zone / Read |
| Zone resources | Include / Specific zone / your domain |

Limit it to the one domain: whoever has the token can change that domain's DNS. An expired token stops updates, so set an expiry date only if you will renew it.

The program uses the first of these that is set:

1. The environment variable `CLOUDFLARE_API_TOKEN`
2. The file named by the environment variable `CLOUDFLARE_API_TOKEN_FILE`
3. The token saved by `setup`

`setup` saves it as plain text that other standard users of the computer can't read. Programs you run and administrators can.

## Configuration

`setup` creates a file for one name. To add more, edit it:

| System | Folder |
|---|---|
| Windows | `%LocalAppData%\cloudflare-ddns` |
| macOS | `~/Library/Application Support/cloudflare-ddns` |
| Linux | `~/.config/cloudflare-ddns` |

```toml
interval = 300             # how often to check, in seconds, at least 60

[[record]]
name = "home.example.com"

[[record]]
name = "vpn.example.com"
types = ["A", "AAAA"]
create = true
```

| Setting | Meaning | Default |
|---|---|---|
| `name` | Full name of the record | required |
| `types` | `"A"` for IPv4, `"AAAA"` for IPv6 | `["A"]` |
| `create` | Create the record if it is missing | `false` |
| `ttl` | `1` for automatic, or 60 to 86400 seconds | keep; 60 for new records |
| `proxied` | Route traffic through Cloudflare | keep; `false` for new records |
| `zone_id` | Skips looking up the domain; the token then doesn't need Zone / Read | looked up |

Every record the program creates or updates gets the comment `cf-ddns synced`, so you can spot it in the Cloudflare dashboard. A different comment on a configured record is replaced.

Run `cloudflare-ddns check` after a change. A running program has to be restarted to notice it.

## Commands

| Command | Purpose |
|---|---|
| `setup` | Ask for everything needed to start |
| `check` | Show the configuration, your address and the existing records |
| `once` | Update the records once |
| `run` | Keep updating until stopped |
| `gui` | Windows only: like `run`, with a [control window](#control-window) |
| `version` | Print the version |

`check`, `once`, `run` and `gui` accept `-config path`. `once`, `run` and `gui` accept `-dry-run`, which changes nothing. `run` accepts `-verbose`. `gui` accepts `-hidden`, which starts it with only the tray icon.

Exit codes: 0 success, 1 something failed, 2 wrong arguments, configuration or token.

## Control window

On Windows, `cloudflare-ddns gui` keeps the records up to date like `run`, and shows an icon in the notification area. Its color says how things are: green when every record is up to date, red when one has a problem, gray while paused. Click it to open a window with your public address, what happened to each record, and the recent changes, with buttons to update now, pause, show the configuration file, and quit. Right-click it for a menu.

Closing the window leaves the program running in the notification area. Starting it a second time opens the window of the running one. The program reads the configuration when it starts: after a change, quit and start it again.

## Running in the background

### Windows

**While you are signed in:** press Win+R, enter `shell:startup`, and create a shortcut there to `cloudflare-ddns.exe`. In its properties, add ` gui -hidden` after the path in *Target* for the [control window](#control-window), or ` run` without it, and set *Run* to *Minimized*.

**Also while nobody is signed in:** open PowerShell as administrator, with the same account that ran `setup`. Adjust the path in the first line:

```powershell
$program = "C:\Tools\cloudflare-ddns.exe"
$task = @{
    Action    = New-ScheduledTaskAction -Execute $program -Argument "run"
    Trigger   = New-ScheduledTaskTrigger -AtStartup
    Principal = New-ScheduledTaskPrincipal -UserId "$env:USERDOMAIN\$env:USERNAME" -LogonType S4U
    Settings  = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 10 -RestartInterval (New-TimeSpan -Minutes 1)
}
Register-ScheduledTask -TaskName "cloudflare-ddns" @task
Start-ScheduledTask -TaskName "cloudflare-ddns"
```

To remove it again:

```powershell
Unregister-ScheduledTask -TaskName "cloudflare-ddns"
```

### macOS, or Linux without root

Run `crontab -e` and add this line with the full path of the program. Cron runs it as you, so it finds what `setup` saved.

```
*/5 * * * * /path/to/cloudflare-ddns once >/dev/null 2>&1
```

### Linux server with systemd

Needs systemd 250 or newer. From a copy of this repository, with the program in the same folder:

```sh
sudo install cloudflare-ddns /usr/local/bin/
sudo mkdir -p /etc/cloudflare-ddns
sudo install -m 644 deploy/config.example.toml /etc/cloudflare-ddns/config.toml
sudo install -m 600 /dev/null /etc/cloudflare-ddns/token
sudo install -m 644 deploy/cloudflare-ddns.service /etc/systemd/system/
```

Edit the configuration, and put the token into the other file:

```sh
sudoedit /etc/cloudflare-ddns/config.toml
sudoedit /etc/cloudflare-ddns/token
```

Start it and look at the log:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now cloudflare-ddns
journalctl -u cloudflare-ddns
```

### Docker

Write a configuration as shown above to `config.toml`, and the token to `token`, in a folder that only you can open (`chmod 700`). The container runs as another user, so both files have to be readable for everyone (`chmod 644`). Then, in that folder:

```sh
docker run -d --name cloudflare-ddns --restart unless-stopped --read-only \
  -v "$PWD/config.toml:/config.toml:ro" \
  -v "$PWD/token:/token:ro" -e CLOUDFLARE_API_TOKEN_FILE=/token \
  ghcr.io/foib/cloudflare-ddns
```

For AAAA records, add `--network host` on a Linux machine with IPv6. Otherwise, the container usually has no IPv6 address, or not the one you want.

## Good to know

- **Is it reachable?** With carrier-grade NAT, the address is correct but belongs to your provider, and nobody can connect to you through it. Compare it with the one your router shows.
- **VPN:** on a computer using a VPN, the program sees the VPN's address.
- **IPv6:** every device has its own address. Run the program on the device that the AAAA record should point to. If the system uses temporary addresses, the record changes along with them.
- **One program per name:** two computers updating the same record would overwrite each other.
- **Several records of one type, or a CNAME:** the program reports an error and changes nothing.

## Building

Needs Go 1.26 or newer:

```sh
go build .
```

Tests, and the programs for a release:

```sh
go test ./...
sh deploy/build-release.sh v1.2.3
```

The [plan](PLAN.md) explains the design.
