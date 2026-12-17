# 38. Monitors check the answer, time its stages, and wait for jobs

## Status

Accepted. Builds on [0010](0010-uptime-monitors-run-in-process.md), [0022](0022-agents-run-monitors-they-are-assigned.md), and [0037](0037-quiet-alerts.md).

## Context

An HTTP monitor looked only at the status code, so a broken page that returned 200 was up. A slow one gave a single number, with no hint whether DNS, the network, or the server was to blame. And a backup that stopped running was invisible, because it has nothing to connect to.

## Decision

- **One package decides.** `internal/engine/httpcheck` sends the request, runs the response checks, and gives the verdict. The server and agents both use it, so a monitor means the same thing from anywhere.
- **Response checks** are plain: contains, doesn't contain, or a JSON value compared with one of six operators. No regular expressions and no scripts. They see the first 1 MB.
- **Header values are secrets.** They are sealed in `monitors.http_headers` and never returned. A stored value can be kept on update only while the monitor goes to the same scheme and host, so nobody can read one by pointing the monitor at their own server. Custom headers and the body don't follow a redirect to another host either. The body is not a secret, and the form says so.
- **Timing** comes from `net/http/httptrace`: DNS, connect, TLS, wait, and download, kept per check. Redirects add to the same numbers. A timeout names the stage it happened in.
- **Heartbeats** are a fourth protocol on the same table, so alerts, maintenance, snoozes, status pages, and plan limits work unchanged. `next_run_at` is the deadline. The scheduler claims an overdue one like any due monitor, and records a miss unless a call arrived in between. A job that stays silent is recorded once per period.
- The heartbeat address holds 256 random bits and is the only credential. Calls are limited per address and per monitor.
- Agents need 0.7.0 to run customized requests. Saving one for an older agent is refused, and the server doesn't hand it out, because an old agent would send a plain GET and report it as up.

## Consequences

- Only HTTP checks have timing. A TCP or ICMP check is already a single stage.
- The same URL can be monitored twice when the requests differ.
- Heartbeats know a period, not a calendar. A job that runs on weekdays needs a period and grace that cover the weekend.
- Heartbeats are left out of the response-time chart, since a job's run time isn't a response time.
- Checks are kept for 30 days, so a monthly job shows its last run and little history.
