# docker-tui

docker-tui is a terminal app to manage Docker containers for local development.
It uses the `docker` command that Docker Desktop installs.

![The logs of an API container, with colors for levels, paths, and numbers](docs/images/logs.png)

| | |
|---|---|
| ![Stats tab](docs/images/stats.png)<br>**Stats:** CPU, memory, network, and disk of one container | ![Resources page](docs/images/resources.png)<br>**Resources:** the load, the disk space, and what you can clean up |
| ![Compose file tab](docs/images/compose.png)<br>**Compose file:** the project file with colors | ![Docker Hub page](docs/images/hub.png)<br>**Docker Hub:** find an image, select a version, and run it |

The screenshots show a demo project in the [bebo](https://github.com/vasantharaja200295/bebo) terminal.

## Start

```powershell
docker-tui              # use the current folder
docker-tui E:\my-app    # use a different folder
```

If the folder has a compose file or a Dockerfile, that project is at the top of the list.
docker-tui remembers each compose project that it sees. You can start it later from any folder.

## Screen

- **Left:** your containers, in groups by compose project.
- **Right:** details of the selected item, in tabs: Overview, Logs, Stats, Shell, Database, Settings, Compose file.
- **Line at the top:** the keys that work on the selected item.

| Mark | Meaning |
|------|---------|
| `●` | running |
| `◐` | not ready, or paused |
| `○` | stopped |
| `✗` | crashed |
| `!` | running, but the health check fails |

## Keys

| Key | What it does |
|-----|--------------|
| `1` to `7` | Containers, images, volumes, networks, builds, Docker Hub, resources |
| `↑` `↓` | Select an item |
| `←` `→` | Change the tab |
| `Tab` | Go to the other side |
| `/` | Search the list, the logs on the right side, or Docker Hub |
| `s` | Start or stop |
| `r` | Restart. On an image or a Docker Hub version: run it |
| `u` | Build and start a compose project, or build a Dockerfile |
| `d` | Open the database console (`psql`, `mysql`, `mongosh`, `redis-cli`). On a network: remove a container |
| `a` | On a network: add a container |
| `y` | Copy the address, for example `postgresql://...` |
| `o` | Open the web app in the browser |
| `e` | Open a shell in the container |
| `Ctrl+Q` | Leave the shell or the database console. It stays open |
| `f` | Logs: change between easy logs and original logs |
| `p` | Docker Hub: download the selected version |
| `n` | New container, new network, or new build |
| `c` | Images, builds and resources: clean up |
| `Space` | Resources: select what to clean up |
| `[` `]` | Make the sidebar narrower or wider |
| `b` | Hide the sidebar while you use the right side |
| `x` | Delete. docker-tui always asks first |
| `Ctrl+X` | Cancel a build or a download |
| `?` | Help |
| `q` | Quit |

The mouse also works: click an item, a tab or a key name, and scroll with the wheel.
Drag the border between the two sides to change their size. docker-tui remembers the size.

## Logs

docker-tui shows each log line in columns: time, level, and message. The time is your local time.
It knows the log formats of PostgreSQL, MySQL, MariaDB, Redis, MongoDB and nginx.
It also knows JSON logs, `level=info msg=...` logs, and the usual formats of Python and NestJS.
In the log of a project, each service has its own color, and the lines are in time order.

Press `f` to see the log as the program wrote it.

## Stats

Select a container that runs, and open the Stats tab. The graphs show the last 10 minutes:

- **CPU:** 100% is one full CPU. A container can use more than one.
- **Memory:** what the container uses now, and its maximum.
- **Network and Disk:** the two directions together, for each second.

docker-tui measures only while it is open. The graph starts with 1 minute and grows to 10 minutes.

## Resources

Press `7` to see the load of all containers, the disk space of Docker, and the largest items.

To make disk space free:

1. Select a line below "Clean up". The right side shows the items and what happens if you delete them.
2. Press `Space` to select it or not.
3. Press `c`. docker-tui shows the full list and asks first.

**Caution:** "Stopped containers" and "Unused volumes" delete things that you cannot get back.
They are never selected from the start.

## Shell

1. Select a container that runs.
2. Press `e` for a shell, or `d` for the database console.
3. Type your commands. All keys go to the shell.
4. Press `Ctrl+Q` to go back to docker-tui. The shell stays open.
5. Type `exit` to close the shell.

After `Ctrl+Q`, use `PgUp` or the mouse wheel to see older lines.

## Docker Hub

1. Press `6`. You see a list of popular images.
2. Press `/` and type. The search bar searches all images on Docker Hub.
3. Press `↓` to go to the results. More results load when you get near the end.
4. Press `Tab` to go to the versions. Select one with `↑` `↓`.
5. Press `r` to download and run it, or `p` to only download it.

A green check mark shows an official image.
Press `/` on the right side to search for a version, for example `16-alpine`.

## Networks

Containers in the same network can reach each other by name. This does not work in the default network `bridge`.

1. Press `4`, then `n`, and type a name.
2. Press `a` to add a container to the network.
3. In your app, use the container name as the address, for example `my-db:5432`.

A new container also has a "Network" field.

## Builds

Press `5` to see the builds that Docker remembers, with their logs and errors.
Press `n` to build an image from a Dockerfile, or `r` to build again.

## Icons

The icons need a Nerd Font. If you see empty boxes or wrong pictures, turn the icons off:

```powershell
$env:DOCKTERM_ICONS = "off"
```

If the font of your Zed terminal has no icons, add a second font to the `terminal` part of the Zed settings:

```json
"font_fallbacks": ["JetBrainsMono Nerd Font Mono"]
```

## Ligatures

The font draws the ligatures, for example `->` and `=>`. The terminal of Zed turns them off.
To turn them on, add this to the `terminal` part of the Zed settings:

```json
"font_features": { "calt": true }
```

## Colors

docker-tui uses light or dark colors to match your terminal. If the colors are wrong, set them:

```powershell
$env:DOCKTERM_THEME = "light"   # or "dark"
```

## Build

```powershell
go test .
go build -o docker-tui.exe .
Copy-Item docker-tui.exe $HOME\bin   # install: this folder is in the PATH
```

In Zed, the task "Docker" starts the installed app in the folder of the open project.

## Files

- `docker.go` runs Docker commands and reads their output.
- `logs.go` reads and colors the logs.
- `shell.go` runs a shell of a container in a tab.
- `hub.go` finds images and versions on Docker Hub.
- `stats.go` measures the containers and draws the graphs.
- `resources.go` has the Resources page.
- `networks.go` has the Networks page.
- `builds.go` has the Builds page.
- `main.go` has the state, the keys and the actions.
- `view.go` draws the screen.
- `icons.go` has the icons.
