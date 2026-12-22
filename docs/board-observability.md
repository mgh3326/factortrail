# Board observability

How to read one candidate-board request in Sentry and Grafana, and how to
measure the board from outside. The board profile is the only profile that
sends traces. The sections on the metrics listener and the scrape describe the
service's own endpoints; the scrape setup itself is operator-owned and not in
this repository.

## What one request produces

Every request on the board's main listener, except `/healthz` for traces,
produces:

- a Sentry transaction named by method and route template, such as `GET /`,
  `GET /symbol`, `GET /events`. The raw path and query are never part of the
  name. Its tags are `route` and `request_id`, and its extra data holds the
  integer `http.response.status_code` and `http.response.body.size`;
- one child span per stage that ran, named by the stage;
- the Prometheus series for the request (`factortrail_http_requests_total`,
  `factortrail_http_request_duration_seconds`,
  `factortrail_http_response_size_bytes`) and one
  `factortrail_request_stage_duration_seconds` sample per stage;
- the response headers `X-Request-Id` and `Server-Timing`.

`/events` is a stream: it enters the three HTTP series above once, when the
stream closes, with the final status, its whole duration and every byte
written. The board summary (`factortrail_board_route_seconds`) still samples at
the first application event and not for a stream that closes without one; the
first event time is in `factortrail_board_route_seconds` only.

A client can send its own `X-Request-Id` (8 to 64 letters, digits or hyphens)
to find its request later. Any other value is replaced by a generated id.

## Stages

| Stage | What it times | `queries` | `rows` |
| --- | --- | --- | --- |
| `auth` | the Cloudflare Access assertion check. It ends when the board runs, or when the request is rejected. A cold JWKS fetch is inside it. | 0 | 0 |
| `scoring.runs` | the runs list read from the auto_trader scoring API (`Runs`, or `LatestRun` with a limit of one) | 1 per read | runs returned |
| `scoring.run` | one run read | 1 per read | candidate rows across the run's boards |
| `scoring.symbol` | one symbol's evidence read | 1 per read | candidate rows across the run's boards |
| `chart.bars` | the stored bar read of a chart (`GetBars`, every page of one view); runs beside `chart.pivots` and only when the 30 s shared read is not fresh | 1 per read | bars returned |
| `chart.pivots` | the pivot read of a chart (`PivotLevels`) | 1 per read | pivots returned |
| `render` | executing the page or the htmx fragment template | 0 | 0 |

`db.query` and `redis.read` are reserved names. At this revision the board
reads only the scoring HTTP API on request paths. Postgres and Redis are
checked only by `/healthz`, so no span carries those names yet. A read added
later should use them, and the stage tables here then need a row.

A rejected request (401 or 403) has the `auth` span only. A failed read
records one query with no rows, so the query count still reflects the work
attempted.

## Reading it in Sentry

- Performance: filter by `transaction:"GET /"` or by `transaction.op:http.server`.
- One request: search by `request_id:<id>`, using the id the response carried
  in `X-Request-Id`. A client that sends its own id can search for it directly.
- Waterfall: `auth`, then `scoring.runs` or `scoring.run`, then `render`. Read
  `queries` and `rows` on the scoring span to tell a slow read from a large one.
- `GET /events` is a server-sent stream, so its transaction lasts as long as the
  stream, up to the assertion's expiry. Exclude it from latency views.
- Traces are sampled at 1.0 on the board, so every request is sent. Watch the
  Sentry quota.
- 5xx responses and panics still arrive as error events, tagged with the route.

## Reading it in Grafana

The metrics exist only when the board process runs with
`FACTORTRAIL_METRICS_ADDR=<loopback IP>:<port>` and something on the same host
scrapes that port. Both are deployment settings, not repository settings. Before
this change every board request was labelled `route="other"`, so a panel
filtered on `/` or `/symbol` showed no samples. The board's routes now have
their own labels.

PromQL examples (the rate windows are a starting point):

```promql
# request rate and status class, per route
sum by (route, class) (rate(factortrail_http_requests_total{route=~"/|/symbol|/run-notice|/assets"}[5m]))

# p50 and p95 latency per route, excluding the event stream
histogram_quantile(0.95, sum by (le, route) (rate(factortrail_http_request_duration_seconds_bucket{route=~"/|/symbol|/run-notice"}[5m])))

# p95 of each stage
histogram_quantile(0.95, sum by (le, stage) (rate(factortrail_request_stage_duration_seconds_bucket[5m])))

# median response size per route
histogram_quantile(0.5, sum by (le, route) (rate(factortrail_http_response_size_bytes_bucket[5m])))

# share of 5xx responses
sum(rate(factortrail_http_requests_total{class="5xx"}[5m])) / sum(rate(factortrail_http_requests_total[5m]))
```

## Measuring from outside: `board-measure`

`cmd/board-measure` reads the first screen, a market switch and one symbol
detail, a number of times each. For each load it reports the time to first
byte, the total time of the page, its size and request count, and the p50 and
p95 of each. It also reports each stage's p50 and p95 from the response's
`Server-Timing`, and how many loads echoed the request id it sent. A load that
did not echo its id is counted as unjoined.

```sh
go run ./cmd/board-measure -base https://<board-host> -n 20 -assertion-file <file>
```

- `-assertion-file` holds the Cloudflare Access assertion the board expects in
  the `Cf-Access-Jwt-Assertion` header. Take it from an authorized browser
  session and never commit it. The tool sends it and never prints it.
- `-switch-market` picks the market for the switch scenario (default `us`).
- `-timeout` bounds each request (default 15 seconds).
- Exit status is `0` when every load succeeded, `1` when a load failed (the
  table names the first status), and `2` when the invocation is refused.

What it does not do: it sends only GET requests and changes nothing. It runs
no JavaScript, so it measures the HTML document and not the htmx swaps. It
fetches the page's `/assets` files on every load, as a browser with a cold cache
would, and counts them as requests and bytes, but it times only the document.
The symbol scenario uses the first symbol link on the first screen, and is
skipped when there is none.

Use these numbers to decide whether the board needs a change, such as lazy
loading its detail tabs. The board's layout and data stay as they are.
