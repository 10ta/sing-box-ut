# Dashboard

**English** · [简体中文](dashboard.zh-CN.md)

Each release also builds upstream's web dashboard, [sing-box-dashboard](https://github.com/SagerNet/sing-box-dashboard), which sing-box's own `api` service serves; no Clash API or external panel is needed. Added to it:

- Right click a node card (long press on touch): tests that node at once, without a menu.
- Right click the blank area, the header or the collapsed dots of a group card: tests the whole group. The core goes through nested groups level by level. Every node of the group spins until its own result arrives; results come in node by node (an official core shows a group's results only once its slowest node has answered or timed out after 15 s).
- Left click a group's header or its collapsed dots: expands or collapses it (upstream's own since 1.15.0-beta.3, replacing ours).
- Click a node's delay (or "—" when it has none): runs a [quality test](groups.md) of that node. It shows "median ms · loss %", coloured by score; the tooltip has p90, jitter and the sample count, and ⚠ marks a member that `ut_quality` or `ut_balance` leaves out. For a node with `ut_reroute` the test also checks its route: the badge then ends in ⇄N (N = moves to a fresh route so far), and the tooltip shows the route in use against the fresh ones and whether new connections moved. The icon next to a group's URL test button quality-tests the whole group, node by node.
- **Settings → Preferences** (`#/settings/preferences`): a background image (URL or local file) with card opacity, background blur and a mask; the test URL, `https://cp.cloudflare.com` by default; and the samples per quality test, 10 by default (3 to 30).
- In a browser, the dashboard's live updates (groups, status, logs, …) run over WebSocket instead of HTTP requests that stay open. Browsers allow six HTTP/1.1 connections per host across all tabs, and these updates used to fill them, so a URL test waited seconds before it was even sent. Behind a proxy that does not pass WebSocket, each update falls back to the old way.

The test URL applies to single nodes and selector groups. A `urltest` group keeps the `url` from its own configuration, since it picks its node from those results; without one it uses sing-box's default, `https://www.gstatic.com/generate_204`. The dashboard sends the URL in an `X-UT-URLTest-URL` request header, and asks for a quality test with `X-UT-URLTest-Samples`; the core returns the results in the groups it already streams (an unknown protobuf field that other clients skip). An official core ignores the header and uses its default; reached from another origin, an official core rejects the header (CORS) and the test fails.

Point the `api` service at the `dashboard-pages` branch, which every release updates (add `http_client` if GitHub is not reachable directly):

```json
"services": [
  {
    "type": "api",
    "tag": "dashboard-in",
    "listen": "0.0.0.0",
    "listen_port": 9010,
    "dashboard": {
      "enabled": true,
      "path": "dashboard",
      "download_url": "https://github.com/10ta/sing-box-ut/archive/refs/heads/dashboard-pages.zip",
      "update_interval": "1d"
    }
  }
]
```

Then open `http://<host>:9010/dashboard/`. The core must be this repository's build (the sidebar shows the core's version): an official core keeps the old files until `update_interval` has passed after a URL change, and ignores the test URL. To get the new dashboard at once on any core, stop sing-box, delete the `path` directory and start it again. For a fixed version, use a release's `sing-box-dashboard_<version>.zip` instead. The dashboard is built from the commit that the Windows client of the same sing-box version bundles, so its API matches the core; SFW carries the same changes.
