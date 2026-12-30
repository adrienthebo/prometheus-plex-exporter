# Prometheus Exporter for Plex

Expose library playback, storage, and host metrics in a Prometheus format.

# Configuration

The exporter is configured via required environment variables:

- `PLEX_SERVER`: The full URL where your server can be reached, including the scheme and port (if not 80 or 443). For example `http://192.168.0.10:32400` or `https://my.plex.tld`.
- `PLEX_TOKEN`: A [Plex token](https://support.plex.tv/articles/204059436-finding-an-authentication-token-x-plex-token/) belonging to the server administrator. 

## Getting a token

The `login` command signs in to plex.tv and prints a token for `PLEX_TOKEN`:

```bash
docker run --rm -it ghcr.io/adrienthebo/prometheus-plex-exporter login
```

It prints a link to stderr. Open it, sign in as the server administrator, and the token appears on stdout. The token shows up as its own device, `prometheus-plex-exporter`, under Authorized Devices in your Plex account settings, where you can revoke it.

# Running

The exporter runs via Docker:

```bash
docker run \
  -name prom-plex-exporter \
  -p 9000:9000 \
  -e PLEX_SERVER="<Your Plex server URL>" \
  -e PLEX_TOKEN="<Your Plex server admin token>" \
  ghcr.io/adrienthebo/prometheus-plex-exporter
```

Or via Docker Compose:

```yaml
prom-plex-exporter:
  image: ghcr.io/adrienthebo/prometheus-plex-exporter
  ports:
    - 9000:9000/tcp
  environment:
    PLEX_SERVER: <Your Plex server URL>
    PLEX_TOKEN: <Your Plex server admin token>
```

`latest` is the most recent release. Releases are also tagged by version, such as `0.2.0` and `0.2`. Every push to `main` publishes `main` and `sha-<commit>`.

A sample dashboard can be found in the [examples](examples/dashboards/Media%20Server.json)

# Session Metrics

The exporter follows sessions through the Plex notification websocket. Each session metric carries the play labels, including the session ID and whether the client is on the `lan` or `wan`.

| Metric | Type | Meaning |
| --- | --- | --- |
| `plays_total` | counter | 1 for each session that started playing |
| `play_seconds_total` | counter | Time the session spent playing |
| `buffer_events_total` | counter | Times the session entered the buffering state |
| `buffering_seconds_total` | counter | Time the session spent buffering, including buffering before playback starts |
| `session_bandwidth_kbps` | gauge | Bandwidth Plex reports for the session |
| `transcode_speed` | gauge | Transcode speed, where 1.0 is real time; only for transcoded sessions |
| `transcode_throttled` | gauge | 1 while Plex throttles the transcode because it is far enough ahead of playback |
| `transcode_lead_seconds` | gauge | Seconds of media the transcode has ready past the position the player last reported |

Players report their position about every 10 seconds, and every 20 to 30 seconds while Plex throttles the transcode. While a session plays, `transcode_lead_seconds` therefore reads high by up to the time since the last report. While a session buffers the position doesn't move, so the lead is accurate to within the 5 seconds between transcode updates. A lead that grows while the session buffers means the player isn't fetching media Plex already has ready. A negative lead means the player is waiting on a position the transcode hasn't reached, such as after a seek.

The gauges disappear when a session stops. The counters remain for one to two minutes after it stops.

# Plex Availability

The exporter refreshes server and library state from Plex every 5 seconds. `plex_up` is 1 when the last refresh succeeded, and 0 when it failed or none has succeeded yet. If Plex is unreachable when the exporter starts, the exporter serves metrics and retries until Plex answers. It exits at startup if Plex rejects `PLEX_TOKEN`.

# Exporting Metrics

The simplest way to start visualizaing your metrics is with the Free Forever [Grafana Cloud](https://grafana.com/docs/grafana-cloud/) and [Grafana Agent](https://grafana.com/docs/agent/latest/).

Here's an example config file that will read metrics from the exporter and ship them to [Prometheus](https://grafana.com/docs/grafana-cloud/data-configuration/metrics/metrics-prometheus/) via `remote_write`:


```yaml
metrics:
  configs:
  - name: prom-plex
    scrape_configs:
      - job_name: prom-plex
        static_configs:
          - targets:
            - <IP/address and port of the exporter endpoint>
    remote_write:
      - url: <Your Metrics instance remote_write endpoint>
        basic_auth:
          username: <Your Metrics instance ID>
          password: <Your Grafana.com API Key>
```

# Development

Install the pinned tools with `mise install`, then run `hk install` to check formatting, lint and commit messages on each commit. `hk check --all` runs the same formatting and lint checks that CI runs on pull requests, and `hk fix --all` applies gofmt and golangci-lint fixes.

# Releasing

1. Fetch tags with `git fetch --tags`, then prepend the release's changes to `CHANGELOG.md` with `git cliff --unreleased --tag vX.Y.Z --prepend CHANGELOG.md`, and add highlights by hand if they help.
2. Merge that change as `chore(changelog): prepare vX.Y.Z release`.
3. Tag the merge commit `vX.Y.Z` and push the tag. CI publishes the image and creates a GitHub release from that version's `CHANGELOG.md` section.

Commit subjects must follow [Conventional Commits](https://www.conventionalcommits.org/). git-cliff leaves out any commit that doesn't.
