# Changelog

## [0.2.0] - 2026-12-29

First release from this fork, with the changes since v0.1.0.

### Highlights
- **Session health metrics**: Buffering, bandwidth, transcode speed, throttling, and how far each transcode is ahead of the player.
- **Plex availability**: `plex_up` reports whether the last refresh from Plex succeeded. The exporter keeps serving scrapes while Plex is slow or down, retries Plex at startup, and reconnects when the notification websocket closes.
- **Token sign-in**: The `login` command signs in to plex.tv and prints a token for `PLEX_TOKEN`.
- **Accurate counts**: `transmit_bytes_total` no longer counts the same bandwidth entries twice, `server_info` reports only the running Plex version, and plays that Plex no longer lists are stopped.
- **Images**: Multi-arch images for linux/amd64 and linux/arm64 on GHCR, built with Go 1.27.

### Features
- **sessions**: Export buffering, bandwidth and transcode metrics (cd8d73c)
- **login**: Sign in to plex.tv to obtain a token (4769453)
- **sessions**: Export how far each transcode is ahead of the player (2a7adb0)

### Bug Fixes
- **sessions**: Stop plays that Plex no longer lists (d5bfc5e)
- **sessions**: Put library labels on play metrics in their declared order (95d50c4)
- **listener**: Keep the websocket alive with pings, not text frames (#7) (5081d4f)
- **server**: Stop recounting bandwidth entries after a quiet refresh (1d1af04)
- **server**: Keep serving scrapes while Plex is unresponsive (007ed76)
- **server**: Report only the running Plex version in server_info (548ca85)
- **listener**: Reconnect to Plex instead of exiting when the websocket closes (e9f5b9c)
- **server**: Retry Plex at startup and report plex_up (de3e3f3)
- **deps**: Update module github.com/gorilla/websocket to v1.5.3 (d861caf)
- **server**: Treat any error status from Plex as a failed refresh (6fb0dc8)

### Documentation
- **readme**: Note slower position reports while throttled (0a231a4)

### Miscellaneous
- Compile the binary inside the Docker build (b03910d)
- Run tests and publish a multi-arch image to this repo's GHCR (1b57ad1)
- **server**: Reset the bandwidth counter so repeated test runs pass (157d2c4)
- Move to supported Go 1.27 and Alpine 3.25 (8bef4c3)
- Configure Renovate to keep dependencies current (1beb52a)
- **deps**: Pin go-plex-client fork to its master (340d947)
- **renovate**: Open PRs only for security fixes (65a40b4)
- Publish versioned releases from v* tags (2880116)

## [0.1.0] - 2024-08-21

The last commit of [jsclayton/prometheus-plex-exporter](https://github.com/jsclayton/prometheus-plex-exporter), 041ea97, which upstream never released.

- Server metrics: `server_info`, `host_cpu_util` and `host_mem_util`.
- Library metrics: `library_duration_total` and `library_storage_total`.
- Play metrics: `plays_total`, `play_seconds_total`, `estimated_transmit_bytes_total` and `transmit_bytes_total`.
- Single-arch images at `ghcr.io/jsclayton/prometheus-plex-exporter`, tagged `latest` and `main`.
