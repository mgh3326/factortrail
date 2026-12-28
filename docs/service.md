# Service, authentication and release policy

This page describes how `factortrail serve` starts, who may call it, and how
changes reach production. It holds names only: no hostnames, addresses,
accounts or secrets.

## Commands

```text
factortrail serve    run the selected MCP or board profile
factortrail migrate  apply pending factortrail schema migrations
factortrail version  print the build revision
```

`version` prints the revision set at build time (`-ldflags "-X main.revision=<sha>"`,
passed to the image as the `REVISION` build arg). Without it, the VCS revision
that `go build` records is used, and `unknown` when neither exists.

## What the `retro` profile exposes

| Route | Authentication | Purpose |
| --- | --- | --- |
| `/mcp` | Cloudflare Access assertion | MCP over stateless Streamable HTTP, server name `Factortrail` |
| `/healthz` | none | `GET` returns `200` with an empty body; in `retro` `db` mode, `503` when the [database read check](#get_bars-직접-읽기-autotrader_reads) fails |

Every other path is `404`. The process binds `127.0.0.1:8820` unless told
otherwise. It makes no outbound call except the Access key-set (JWKS) fetch,
the calls of the auto_trader provider (see [Retro tools](#retro-tools)) and,
only when a Sentry DSN is set, error reports to that DSN's host (see
[Observability](#observability)). Direct PostgreSQL and Redis connections are
opened only by the board profile.

## Profiles

The server starts with exactly one explicit profile (`--profile` or
`FACTORTRAIL_PROFILE`), either `retro` or `board`. An empty or unknown name
refuses to start. The MCP profile uses a static table in `internal/mcp/profile.go`.
The web route table is defined in `internal/board`.

`tools/call` and `tools/list` are checked against the active profile on every
request, so a handler that exists on the server but is not in the profile is
neither listed nor callable. The `retro` profile includes the base tools
listed under [Retro tools](#retro-tools). The write-pool DSN enables additional
Factortrail tools, including [trading criteria](#내-매매-기준-hk-9196).

Adding a tool is one row in the profile's table plus its handler.

## Configuration

A flag overrides its environment variable. Values never live in Git.

| Name | Kind | Meaning |
| --- | --- | --- |
| `--profile` / `FACTORTRAIL_PROFILE` | required | `retro` or `board` |
| `--addr` / `FACTORTRAIL_ADDR` | optional | listen address, with separate loopback default ports for each profile |
| `--public-host` / `FACTORTRAIL_PUBLIC_HOST` | optional | the one trusted public `Host` value behind a reverse proxy |
| `FACTORTRAIL_ACCESS_TEAM_DOMAIN` | env only | Access team domain (bare host name) |
| `FACTORTRAIL_ACCESS_AUD` | env only | Access application audience tag |
| `FACTORTRAIL_ACCESS_ALLOWED_EMAILS` | env only | comma-separated operator email allowlist |
| `FACTORTRAIL_MCP_READER_CLIENT_IDS` | env only | optional, `retro` only: comma-separated service-token Client IDs admitted to `/mcp` as read-only readers, see [MCP readers](#mcp-readers). Unset: no service token reaches `/mcp` |
| `FACTORTRAIL_RETRO_BASE_URL` | env only | base URL of the auto_trader `retro/v1` API (`http` or `https`, host only, no user info, query or fragment) |
| `FACTORTRAIL_RETRO_TOKEN_FILE` | env only | path of the file that holds the upstream read token |
| `FACTORTRAIL_AUTOTRADER_READS` | env only | `http` 또는 `db` (보드 프로필에서 보드 PostgreSQL 설정 시 기본 `db`, 그 외 `http`). `db`이면 `retro` 프로필의 MCP `get_bars`가 AT HTTP 대신 읽기 전용 Postgres에서 봉을 직접 읽습니다. 자세한 내용은 [get_bars 직접 읽기](#get_bars-직접-읽기-autotrader_reads)를 보세요 |
| `FACTORTRAIL_STORED_CHART_POSTGRES_DSN` | env only | read-only Postgres URL of the `factortrail_board_login` reader for stored chart and retro stock bars. Required in the `retro` profile for `FACTORTRAIL_AUTOTRADER_READS=db`; optional in `retro` HTTP mode when `FACTORTRAIL_PREDICTIONS_POSTGRES_DSN` is set |
| `FACTORTRAIL_PREDICTIONS_POSTGRES_DSN` | env only | optional write-pool URL of the Factortrail-owned `factortrail` schema (same URL rules as the board DSN), see [Chart predictions](#chart-predictions). `migrate` runs it as the schema owner, `serve` as a non-owner role. Unset: the prediction tools are not registered |
| `FACTORTRAIL_METRICS_ADDR` | env only | optional loopback `IP:PORT` of the metrics listener, see [Observability](#observability) |
| `FACTORTRAIL_SENTRY_DSN` | env only | optional Sentry DSN; error reporting is off when unset |
| `FACTORTRAIL_SENTRY_ENVIRONMENT` | env only | optional Sentry environment name |
| `--dev` | flag only | local testing mode, see below |

The two retro upstream settings go together for both profiles: both set, or
both unset. With neither, the process starts, the retro profile tools stay
listed, and each call answers that the upstream is not configured; the board
profile runs without retro.

The upstream read token (`RETRO_API_READ_TOKEN` on the auto_trader side) is
read from the file named by `FACTORTRAIL_RETRO_TOKEN_FILE`, once, when the
process starts. It is never taken from a flag, argv or an environment
variable, and never baked into the image or a build argument. The file holds
one token of printable ASCII (a trailing newline is ignored) and is at most
4 KiB. A token rotation is a new file content plus a restart.

## Startup refusals

The process exits with status `2` and a message that names settings, never
their values, when:

- any of the three Access settings is missing in production, or only some of
  them are set (also in `--dev`);
- the team domain is not a bare host name, or an allowlist entry is not an
  email address;
- the profile is empty or unknown;
- `--dev` is combined with a listen address that is not loopback;
- `--public-host` is not a bare host name with an optional port;
- only one of `FACTORTRAIL_RETRO_BASE_URL` and `FACTORTRAIL_RETRO_TOKEN_FILE`
  is set, the base URL is not an `http` or `https` URL with a host (or carries
  user info, a query or a fragment), or the token file cannot be read, is empty,
  is larger than 4 KiB or does not hold a single printable ASCII token;
- `FACTORTRAIL_METRICS_ADDR` is set but is not an IP literal that is loopback
  with a port (`localhost`, an empty host, `0.0.0.0` and any non-loopback
  address are refused);
- `FACTORTRAIL_SENTRY_DSN` is set but does not parse as a Sentry DSN. The
  message names the setting, never the value.
- `retro` 프로필이 `db` 모드인데 `FACTORTRAIL_STORED_CHART_POSTGRES_DSN`이
  없거나, 그 로그인으로 [get_bars 읽기 점검](#get_bars-직접-읽기-autotrader_reads)이
  실패하면 기동하지 않습니다.

## Authentication

Authentication runs before the SDK handler sees a request, in
`internal/auth`. `Verifier.Require` wraps any `http.Handler`, so a future
route uses the same gate.

1. The request must carry exactly one `Cf-Access-Jwt-Assertion` header.
   Anything else, including a request with only an `Authorization: Bearer`
   header, is `401`. Inbound bearer tokens do not exist in P0.
2. The assertion must be a JWT signed with RS256 (any other `alg`, including
   `none` and `HS256`, is refused), with issuer `https://<team domain>`, the
   configured audience, and valid `exp`, `nbf` and `iat` with 30 seconds of
   clock skew. `exp` is required.
3. The identity is the verified `email` claim, matched exactly (ASCII
   case-insensitive) against the allowlist. A plain email header is never an
   identity. An assertion without an email claim, such as a service-token
   assertion, is not an operator and gets `403` unless it is an
   [MCP reader](#mcp-readers), as does an email that is not
   on the allowlist.

An assertion that is present must verify. There is no fallback to another
credential after a bad assertion. When a valid assertion is accompanied by a
bearer header, the assertion decides and the `Authorization` header is removed
before the request moves on.

Failures answer `401` or `403` with a body that carries no detail
(`{"error":"unauthorized"}` or `{"error":"forbidden"}`).

### MCP readers

An unattended client that only looks things up can use a Cloudflare Access
service token instead of an operator login. `FACTORTRAIL_MCP_READER_CLIENT_IDS`
names the Client IDs. Such a request must pass every JWT check above; its
`common_name` must match exactly.

A reader lists and calls only `retro_day`, `retro_symbol`, `retro_decisions`,
`retro_trades`, `retro_timeline`, `retro_funnel`, `retro_scoreboard`,
`retro_positions`, `get_bars`, `data_gaps`, `latest_symbol`,
`retro_symbol_minutes` and `holdings`. The list is closed
(`liveReaderTools` in `internal/mcp/profile.go`): a new tool stays out until it
is added there. `holdings` shows real account positions. Any other tool is
refused as unknown, and any method but `POST` is `403`.

The board's reader list and this one are separate. Startup is refused in either
profile when one ID is on both, or when this list is set without all three
Access settings, also with `--dev`. Each admitted request logs `auth.mcp_reader_admitted`.

To turn it on, add an Access policy with the action Service Auth
(`non_identity`) for that one token to this application, set the variable and
restart. To turn it off, unset the variable and restart, or delete the policy
or the token.

### Key set

The signing keys come from `https://<team domain>/cdn-cgi/access/certs`,
fetched with a 10 second timeout, no redirects and a 1 MiB limit, and cached
for 10 minutes. The set is prefetched at startup (a failure is logged and
retried in the background, never fatal) and renewed in the background at 70%
of the TTL, with jittered backoff on failure. A fetch also happens on a
request when the cached set is stale or a key id is unknown, at most once
every 30 seconds, whether or not the last attempt succeeded. The refresh
runs on its own timeout, not on the request that triggered it, so a client
that disconnects cannot break it for others. A request with a usable set
never waits on a fetch. When a refresh fails with a transport error, a
timeout or a 5xx status, the last successfully fetched set stays usable for
30 minutes past its TTL (logged as `auth.keys_stale`); a 2xx body that does
not parse, or an unknown key id with a fresh set, behaves as before, and past
the grace expired keys are refused. Every refresh logs success or failure.
RSA keys below 2048 bits are ignored.

## Host and Origin

The SDK refuses a request that reaches a loopback listener with a non-loopback
`Host` header (DNS rebinding protection). A reverse proxy on loopback forwards
the public `Host`, so that guard would block legitimate traffic.

- Without `FACTORTRAIL_PUBLIC_HOST`, the SDK guard stays on. Run behind a
  proxy only after setting it.
- With `FACTORTRAIL_PUBLIC_HOST=<host>`, the SDK guard is turned off and the
  handler admits exactly that `Host` (ASCII case-insensitive) and refuses every
  other value with `403`. A port is part of the value if it is set.
- Cross-origin browser requests (`Sec-Fetch-Site` other than `same-origin`,
  or a foreign `Origin`) are refused with `403` in both cases. Clients that
  send neither header, such as MCP clients, are unaffected.

## Dev mode

`--dev` is for local tests only. It is a flag, never an environment setting.
It refuses any listen address that is not `localhost` or a loopback IP
literal. Access settings are optional in dev mode: with none set, `/mcp` is
unauthenticated and the process logs a warning; with all three set they are
enforced as in production; a partial set is still refused.

## Candidate scoring board

Run `factortrail serve --profile board` as a separate process with its own
listener and service lifecycle. Independent processes let the operator restart
or stop the board without interrupting MCP. It uses the same binary and
Cloudflare Access verifier. The loopback default is port `8821`.
Set `FACTORTRAIL_PUBLIC_HOST` for the board's public host behind a reverse proxy.
All three Access settings are required, including with `--dev`.

| Route (GET or HEAD) | Purpose |
| --- | --- |
| `/` | Full market/run board or an htmx candidate fragment |
| `/symbol` | Selected run, board and symbol evidence, or the latest view when no run is selected |
| `/symbol/search` | Resolve a symbol code or name against the board's existing candidate and mover lists |
| `/orders` | Read live order and fill history or manual Alpaca paper orders |
| `/events?market=…` | Stored-run events over SSE (GET streams; 503 while live updates are disabled) |
| `/run-notice?market=…` | Latest run ID as an HTML fragment |
| `/latest-status?market=…` | Background refresh status for the latest cached run |
| `/assets/run-notice.js` | Native EventSource client |
| `/assets/latest-refresh.js` | Latest-run refresh status client |
| `/assets/app.css` | Embedded stylesheet |
| `/assets/htmx.min.js` | Embedded htmx |
| `/criteria` | Latest saved trading criteria, available with the Factortrail write-pool DSN |
| `/mcp` | Streamable HTTP for `board_page` and DSN-gated criteria tools. Requires an operator Access identity. |
| `/healthz` | Empty health response, including direct reader availability when configured |

### Board page tool

The board process serves `board_page` on `/mcp` so an MCP client without a
shell or a browser (Claude Duet) can read the board. Register the connector
with the board's public host and the path `/mcp`. The same endpoint offers the
[criteria tools](#내-매매-기준-hk-9196) when the write-pool DSN is configured.

| Tool | Input | Result |
| --- | --- | --- |
| `board_page` | `path` (required), `query` (optional URL query string without the `?`) | The text of one board page as the board renders it now: headings, tables as rows, links as text. Read-only. |

How it works:

- The tool calls the board's own handlers in process with a synthetic `GET`.
  There is no HTTP hop through Cloudflare, no service token and no new
  credential. The request context carries the verified operator identity, so
  pages that need an operator (the approval inbox) read as that operator.
- `/mcp` on the board uses the same verifier as the `retro` profile: only an
  assertion with an allowlisted operator email passes. The read-only service
  token that the board pages admit for `GET` and `HEAD` is refused with `403`
  on `/mcp`, for every method, before the tool runs.
- Allowlist, closed: `/`, `/symbol`, `/symbol/search`, `/movers`, `/strategies`,
  `/orders`, `/collection-status`, `/order-approvals`,
  `/order-approvals/proposal`, `/order-requests/plans`, `/latest-status`,
  `/run-notice`. Any other path (each `*/confirm` page, `/events`, `/live-rsi`,
  the `POST` routes, assets, a path with a trailing slash or a query inside the
  path) is refused before any handler runs. The query string is passed through
  as given; the page decides what an unknown parameter means.
- Stripping rule: the page HTML is converted to text and every `form`,
  `button`, `input`, `select`, `textarea`, `script`, `style`, `template`,
  `noscript`, `iframe`, `object` and `embed` element is dropped with its
  contents, so no hidden input, nonce, approval hash, confirmation token or
  script reaches the output. A link keeps its text and its target without
  any query parameter whose name contains `nonce`, `hash`, `token`, `secret`,
  `csrf`, `sig`, `key`, `password`, `code_sha` or `otp`; a link to a `/confirm`
  page keeps its text only; `javascript:` and other non-HTTP targets are
  dropped. Attributes other than `href` are never output.
- A handler answer of `400` or above comes back as an error result that starts
  with `HTTP <status>`; a redirect is reported with its sanitized target and
  not followed.
- The text is capped at 80000 bytes. A longer page ends with the line
  `[truncated: the page text exceeded the size limit; narrow it with query parameters]`.
- Calls are counted as `factortrail_mcp_tool_calls_total{tool="board_page"}`
  and `factortrail_mcp_tool_duration_seconds`, and the `/mcp` request has its
  own route label `/mcp` and, with tracing on, its own transaction.

보드 프로세스는 `/mcp`에서 `board_page` 도구를 제공합니다. 셸이 없는 MCP
클라이언트(Claude Duet)가 보드 페이지를 텍스트로 읽는 용도이며, `retro` 프로세스의
`/mcp` 와는 별개 엔드포인트라 커넥터를 board 공개 호스트의 `/mcp` 로 따로 등록해야
합니다. 허용 경로 12개만 읽을 수 있고, `*/confirm` 등 나머지는 핸들러 호출 전에
거부합니다. 폼·버튼·hidden input·nonce·approval hash·확인 토큰·스크립트는 출력에서
모두 제거합니다. 운영자 이메일 Access 신원만 통과하며 읽기 전용 서비스 토큰은 `403` 입니다.

기본 시장 화면은 시장별 마지막 성공 회차를 메모리에서 즉시 표시하고, 회차 목록과 상세 점수는 백그라운드에서 3초 제한으로 갱신합니다. 화면에는 회차 컷오프와 조회 시각을 표시하며 갱신 실패 시 마지막 성공 회차 옆에 안내를 남깁니다. 추가 매수 근거는 보유 수량, 평균 단가, 미실현 수익률, 사유 코드와 기타 필드를 이름을 붙여 표시합니다. 오늘 움직임 표는 저장된 분봉의 간단한 추이와 마지막 시각·가격을 보여 주며, 분봉이 없으면 미수집, 세션 밖 또는 조회 실패 사유를 표시합니다.

매수 보드는 같은 종목의 `new_entry`와 `add_on` 행을 각각 신규 진입과 추가 매수로 표시합니다. 상세 링크는 `row_kind`를 전달해 해당 행의 저장 점수와 요인을 엽니다. 파생 계획은 응답에 입력 행 종류가 있으면 그 종류를 사용하고, 없으면 순위가 있는 신규 진입 행을 우선하며 해당 행이 없을 때 추가 매수 행을 기준으로 삼습니다. 계획은 기준 행에 한 번 표시되고 다른 행에는 기준 행 종류를 안내합니다. 페이지의 계획 종목 수는 같은 종목의 중복 행을 한 번만 셉니다. `row_kind`가 없는 이전 회차는 신규 진입으로 취급합니다.

The order page uses the board process's `FACTORTRAIL_RETRO_BASE_URL`
and read-only `FACTORTRAIL_RETRO_TOKEN_FILE` mount. Set both on the board
deployment. With neither set, the page returns 503 and prompts for a
data connection. Live records use the selected KST date. Manual Alpaca
paper orders use the selected venue's paginated recent history.

Every listed route except `/healthz` requires an Access assertion. HTML and
assets use `Cache-Control: no-store`. htmx history caching is disabled.
Templates use `html/template` contextual escaping. The stylesheet is byte
for byte from rowskim `src/app.css` at
`dd3b8a81429ce642caa688487c4ae88aa85b40b9`.

The vendored JavaScript library is [htmx v2.0.10](https://github.com/bigskysoftware/htmx/tree/v2.0.10),
vendored at `internal/board/assets/htmx.min.js`. Its SHA-256 is
`71ea67185bfa8c98c39d31717c6fce5d852370fcdfd129db4543774d3145c0de`.
The adjacent license is included.

The board needs two environment settings at startup.

| Setting | Meaning |
| --- | --- |
| `FACTORTRAIL_SCORING_BASE_URL` | auto_trader API origin, HTTP or HTTPS. Use HTTPS outside a trusted local network. |
| `FACTORTRAIL_SCORING_READ_TOKEN` | Server-held candidate-scoring API read token. |
| `FACTORTRAIL_RESEARCH_MINUTES_REQUEST_TOKEN` | Optional server-held token for the on-demand AT minute API on the board and MCP. |

The provider sends the token only as `X-Candidate-Scoring-Read-Token` to the
configured origin. The candidate-scoring v1 allowlist adds exactly these
upstream GET routes in `internal/providers/autotrader/scoring.go`.

- `/trading/api/candidate-scoring/runs`
- `/trading/api/candidate-scoring/runs/{run_id}`
- `/trading/api/candidate-scoring/runs/{run_id}/symbols/{symbol}`

The kr swing marker reads one more GET route through the same origin and
token: `/trading/api/kr-swing/signals?date=YYYY-MM-DD` (see
[KR swing marker](#kr-swing-marker)).

When configured with the request token and the retro API settings, a stale or missing live RSI can submit
`POST /trading/api/research-minutes/requests` and read its state with GET at the
same path. The token is sent only as `X-Research-Minutes-Ingest-Token`; the
board coalesces concurrent requests by symbol, venue, session, and session
date. It uses the retro session-observation endpoint as the exchange calendar,
so requests stop on holidays and follow early closes. The symbol page submits
through a same-origin, candidate-validated POST route; its fragment GET only
reads request state. The page polls every five seconds while AT reports an
active collection or the state is temporarily unavailable.

The provider validates market, run ID and symbol before a request, bounds
responses to 4 MiB and requests to 12 seconds, refuses redirects and validates
the projected response. The route allowlist has an HTTP test.
The picker shows the latest 100 stored runs for the selected market. Row
filtering and pagination operate on the selected run, pinned by ID.

### Strategies page

`/strategies` lists the auto_trader strategy registry grouped by stage (live,
live_candidate, mock_running, backtest, then any other stage). Each entry shows
its code SHA, markets, the registry's shared budget limits, the latest profit
factor, trade count and net result after costs and evidence keys of its current
version, stage history and a read-only activity card. The
card shows research/mock/live status, recent signals and fills, why an order
was not bought, the next review date, and the availability and reason for each
activity source. An unavailable source stays visibly unavailable; it is not
shown as a successful empty list. AT activity failures, including HTTP 401 and
404, are shown on that strategy's card. The nav link and the routes exist only
when the base URL and read token below are set.

`/strategies`의 각 전략 카드에는 AT 활동 API에서 읽은 연구·모의 실행 중·실전 실행 중
상태, 최근 신호와 체결, 매수 보류 사유, 다음 검토일, 활동 원천별 제공 여부와 사유가
표시됩니다. 원천을 읽을 수 없으면 빈 목록처럼 표시하지 않고 미제공 또는 조회 실패와
사유를 표시합니다. AT 응답의 HTTP 401·404도 해당 전략의 조회 불가 상태로 표시합니다.

카드에는 "예정 주문"과 "E1 주문 요청" 표도 있습니다. 예정 주문은 그 전략 rule version의
최신 레벨 플랜 active 행(주문가·수량·금액·목표·손절·무효화·만료)이고, 행마다 그 플랜에 반응하는
실행 경로(Fillwire `stratrun -strategy level_plan`의 KRX 모의 매수·축소와 트리거 가격, AT 모의
실행기의 Binance demo·Alpaca paper, KIS·Toss 실계좌 플랜, 장기 플랜, 미확인)를 참고용으로 붙입니다.
실제로 보냈는지와 거부 사유는 E1 표의 데이터로만 보여 주고, 판정의 권한자는 각 실행기입니다.
E1 표는 전략의 의도와 child 요청 상태(미송신·송신 중·접수·거부·불확실)를 보여 줍니다.
stratrun shadow 결정은 아직 저장되지 않아 원천 상태에 `not_persisted`로 나옵니다.

| Setting | Meaning |
| --- | --- |
| `FACTORTRAIL_STRATEGY_BASE_URL` | auto_trader origin of the strategy approval API. Set together with the read token. |
| `FACTORTRAIL_STRATEGY_READ_TOKEN` | Token for registry and activity reads, sent as `X-Strategy-Registry-Token`. |
| `FACTORTRAIL_STRATEGY_APPROVAL_TOKEN` | Optional. Token for approve and pause, sent as `X-Strategy-Approval-Token`. Without it the page is read-only: no button is shown and the confirm and POST routes answer `404`. |

Upstream routes (the contract of hk 8221, in `internal/providers/autotrader/strategies.go`):

- `GET /trading/api/strategy-registry/strategies[?market=]` returns `{"strategies": [...]}`.
  Each strategy has `strategy_id`, `code_sha`, `markets`, `stage`, `version`,
  `budget` (`market_budget_krw` and `default_symbol_budget_krw`, shared by every
  strategy because the registry stores no amount per strategy) and `history`,
  newest first. Each history event has `version`, `stage`, `recorded_at`,
  `evidence_refs` and `metrics`; the page reads metrics and evidence from the
  event of the current `version`.
- `GET /trading/api/strategy-registry/strategies/{strategy_id}/activity` returns the registry stage/history, status, up to 20 signals and fills, why-not-bought details, a nullable next review date, and per-source availability. Two optional keys follow: `planned_orders` (active level plan rows of the strategy's rule versions in the newest live batch, at most 20 per plan market; `sources.planned_orders.truncated_markets` names a market cut at that bound) and `execution_children` (up to 20 E1 intents and child requests for the strategy). More than 120 planned rows or 20 E1 rows is a schema mismatch; an AT that omits them is shown as "not provided yet", never as empty.
- `POST /trading/api/strategy-registry/strategies/{strategy_id}/approve` and `.../pause`
  with body `{"request_id", "code_sha", "market"}` (exactly these fields) and the headers
  `X-Strategy-Approval-Token` and `X-Operator-Email`. With
`FACTORTRAIL_AUTOTRADER_READS=db`, the activity's `planned_orders` and
`level_plan_watch_reasons` come from PostgreSQL and the remaining activity
sources stay on this HTTP route (see [Direct auto_trader reads](#direct-auto_trader-reads-hk-9592)).

Approve appears only on a `live_candidate` strategy and Pause only on a `live`
one. A button opens a confirm page that re-reads the strategy and shows its id,
code SHA, markets and budget. The operator picks the market to decide from the
strategy's markets (one radio each; the choice is required). AT accepts an
approve only for a strategy with exactly that one market, so a multi-market
candidate is refused with `market_mismatch`. A pause stops the whole strategy
whenever the chosen market is among its markets, so the pause confirm page says
every market of the strategy stops; resuming needs a new `live_candidate` and a
new approval. Only the confirm form POSTs. The POST sends the
verified Cloudflare Access email of that request (never a form field, query or
header from the client) and a request id minted when the confirm page is shown,
so a resubmitted form repeats the same id. The POST route needs a same-origin
`Origin` header, like the live RSI request route.

AT answers a decision it refuses with `{"detail": "<code>"}`: 404
`strategy_not_found`; 409 `not_live_candidate`, `not_live`, `code_sha_mismatch`,
`market_mismatch`, `request_id_conflict`; 503 `approval_role_not_provisioned`.
A success answers `replayed`: a request id seen before answers with the stage its
first decision recorded, and the page says nothing changed rather than naming the
current stage.
The page shows the code when it is in the closed set `StrategyRefusalCodes`, with
its Korean reason. Gate refusals (401, 403) carry prose, not a code, and any
other body or code is shown as `upstream_unavailable`; neither is echoed.

### Order approvals and order requests

`/order-approvals`는 auto_trader의 승인함이고, 후보 상세의 "승인 요청 · 현재 레벨 플랜" 구역은
레벨 플랜 한 행으로 주문 요청을 만드는 화면입니다. 설정이 없으면 메뉴, 후보 상세 구역, 아래 보드
경로가 모두 없습니다(`404`).

| Setting | Meaning |
| --- | --- |
| `FACTORTRAIL_ORDER_APPROVAL_BASE_URL` | auto_trader origin of the order approval, order request and level plan APIs. Set together with the approval token. |
| `FACTORTRAIL_ORDER_APPROVAL_TOKEN` | Token of the order approval and order request routes, sent as `X-Order-Approval-Token`. AT requires it to differ from every other token. |
| `FACTORTRAIL_LEVEL_PLANS_TOKEN` | Optional. Token of the level plan read, sent as `X-Level-Plans-Token`. In HTTP mode, without this token the candidate detail shows "플랜 읽기 꺼져 있음" instead of the request buttons. Selecting database mode explicitly enables level plan reads without this token. Order requests still use their own gates. |

Setting only part of the first two, or the level plan token without them, stops
the board profile at startup. The message names settings, never values.

| Board route | What it does |
| --- | --- |
| `GET /order-approvals` | Lists the pending proposals. |
| `GET /order-approvals/proposal?id=` | One proposal. Approve and deny buttons appear only when AT says it is actionable and gives a `nonce` and `approval_hash`; otherwise the block reason is shown. |
| `GET /order-approvals/confirm?id=&action=approve\|deny` | First click: reads the proposal again and shows it with a confirm form. |
| `POST /order-approvals/approve`, `.../deny` | Second click: sends the shown `nonce` and `approval_hash`. |
| `POST /order-approvals/loss-cut-confirm` | A loss cut's second confirmation: the new `nonce` and `approval_hash` plus the `confirmation_token`. |
| `POST /order-approvals/loss-cut-review` | Reads the second confirm page again after a failed read. Decides nothing. |
| `GET /order-requests/plans?market=&symbol=` | The candidate detail section (loaded by htmx): every row of the symbol in the newest batch of each plan market (`kr` reads `kr` and `kr_nxt`, `us` reads `us` and `us_day`). |
| `GET /order-requests/preview?plan_id=[&account=]` | "승인 요청 만들기": the plan values, the accounts, and whether the chosen account goes to board approval or straight to a mock account. Creates nothing. |
| `GET /order-requests/confirm?plan_id=&account=` | Confirm page. Mints the `request_id`. |
| `POST /order-requests` | Creates the request. The only board route that does. |

Every upstream call to the approval and request routes sends
`X-Order-Approval-Token` and the verified Cloudflare Access email of that request
as `X-Operator-Email`; no form field, query or client header can name the
operator. Every board `POST` needs a same-origin `Origin` header, and the order
pages answer `Referrer-Policy: same-origin` (the rest of the board keeps
`no-referrer`) because a browser posts a plain form from a `no-referrer` page
with `Origin: null`. Prices, quantities and amounts on these pages are not
rounded. A rung result that proves neither acceptance nor refusal (`unverified`
or an unknown value) is shown as "주문 접수 여부를 확인할 수 없습니다" with a
warning to check the broker's order history first. One confirm
page has one `request_id`: after a timeout or an unclear answer the failure and
result pages resend that same id, which AT handles once.

Upstream routes (auto_trader@df84a9f, in
`internal/providers/autotrader/orderboard.go`):

- `GET /trading/api/order-approvals/pending` and `GET /trading/api/order-approvals/{proposal_id}`.
- `POST /trading/api/order-approvals/{proposal_id}/approve|deny|loss-cut-confirm`
  with body `{"nonce", "approval_hash"}`, plus `"confirmation_token"` for the loss
  cut confirmation. A first loss cut approval answers
  `loss_cut_confirmation_required` with that token and sends no order; the board
  reads the proposal again for the new binding, which AT keeps valid for a short
  time (about 90 seconds).
- `GET /trading/api/order-requests/preview?plan_id=&account=` and
  `POST /trading/api/order-requests` with body `{"plan_id", "account", "request_id"}`
  (exactly these fields). A live account's proposal waits in the approval inbox
  ("보드 승인 대기"); a mock account's order is sent at once and the page says
  "모의 계좌 결과".
- `GET /trading/api/level-plans/v2?market=&symbol=` with `X-Level-Plans-Token`.
  This is where `plan_id` comes from; stored scoring runs do not carry it. The
  board filters no row by side or state: AT's preview decides which row can make
  an order.

AT's refusal codes are the closed set `OrderRefusalCodes` in
`internal/providers/autotrader/orderrefusals.go`, each with a Korean reason; the
page shows the code, the reason, AT's identifier-shaped sub-reason and remedies.
AT prose is never copied. A route whose AT gate is off answers `404` and is shown
as "AT에서 꺼져 있음" (for the level plan read, "플랜 읽기 꺼져 있음"). Any code or
body outside the set is shown as `upstream_unavailable`.

### Direct board readers

The board can initialize direct readers with the four environment variables below.
Supply all four or omit all four. The retro profile ignores them.

| Setting | Meaning |
| --- | --- |
| `FACTORTRAIL_BOARD_POSTGRES_DSN` | `postgresql://` or `postgres://` URL with explicit user, host and database. Supported query settings are `sslmode`, `sslrootcert`, `sslcert` and `sslkey`. |
| `FACTORTRAIL_BOARD_REDIS_DSN` | `redis://` or `rediss://` URL for database 0. If authentication is used, supply `user:password` or `:password` in URL user info. |
| `FACTORTRAIL_BOARD_REDIS_STREAM_PREFIX` | Literal prefix of approved stream names, including any separator. |
| `FACTORTRAIL_BOARD_REDIS_KEY_PREFIX` | Literal prefix of approved keys, including any separator. |

Provision a dedicated PostgreSQL read-only role with SELECT grants on the
specific board tables. Use `sslmode=verify-full` and `rediss://` when connecting
over a network that requires TLS. Each boarddata PostgreSQL reader opens
connections on demand, with up to four for requests and two reserved for health
checks, including when the reader is used by the MCP server. Both pools use
the same DSN, a two-second connect timeout, and the session settings
`default_transaction_read_only=on`, `statement_timeout=1500` ms, and
`search_path=pg_catalog`. Idle health-check connections expire after one minute.
Table queries added here use schema-qualified names.

### Direct auto_trader reads (hk 9592)

`FACTORTRAIL_AUTOTRADER_READS` picks the read path for the candidate-scoring,
level-plan and strategy-registry reads (the same switch hk 9591 uses for barlab
result reads): `http` (the existing auto_trader HTTP clients) or `db` (read-only
PostgreSQL through `FACTORTRAIL_BOARD_POSTGRES_DSN` as
`factortrail_board_login`). Unset follows the board PostgreSQL configuration:
`db` when `FACTORTRAIL_BOARD_POSTGRES_DSN` is set, else `http`; set `http`
explicitly for rollback. The board PostgreSQL pool needs the complete direct
board reader configuration (all four settings) as before. Each read runs in one
`REPEATABLE READ READ ONLY` transaction with a 1500 ms statement timeout.

| Read | `db` source |
| --- | --- |
| candidate-scoring run list, run detail, symbol detail (with `derived_level_plan` per board/row kind) | `review.candidate_scoring_runs`, `public.level_plan_batches`, `public.level_plans`, and the granted symbol-universe tables for display names |
| level-plans v2 newest live batch | `public.level_plan_batches`, `public.level_plans` |
| strategy registry list | `public.strategy_stage_events` |
| strategy activity `planned_orders` and `why_not_bought.level_plan_watch_reasons` | `public.level_plan_batches`, `public.level_plans` |
| strategy activity `signals`, `fills`, `execution_children`, `next_review_date`, and the other source-availability flags | auto_trader HTTP `/trading/api/strategy-registry/strategies/{strategy_id}/activity` (merged with the direct parts) |

Approve/pause and order approval/request writes stay on auto_trader HTTP, and the
kr swing/signals reads stay on HTTP until hk 9591 covers them. The activity
sources that could not be reproduced from the board reader's granted tables
therefore remain on HTTP: `mock_strategy_orders`, `kis_mock_signal_ledger`,
`kiwoom_mock_signal_ledger`, `kis_mock_order_ledger`,
`kiwoom_mock_order_ledger`, `execution_children`, `kis_live_p2_nxt_events`,
`kis_us_daymarket_pilot_events` and `long_horizon_theses`. The static
`level_plan_executor_refusals` and `stratrun_shadow_decisions` sources stay
`not_persisted`. The `crypto_instruments` grant exposes only `id`, `venue` and
`venue_symbol`, so a Binance USD-M symbol's display name is derived by removing
its `USDT` suffix from the granted `venue_symbol`.

한국어 요약: `FACTORTRAIL_AUTOTRADER_READS`(hk 9591과 같은 스위치)를 `db`로 두거나
설정을 비워 두고 보드 PostgreSQL 설정을 모두 채우면(PostgreSQL DSN이 있으면 기본 `db`)
후보 점수 회차 목록·상세·종목 상세(보드·행 종류별 `derived_level_plan` 포함), 레벨 플랜 v2 최신
live 배치, 전략 레지스트리 목록과 활동의 `planned_orders`·`level_plan_watch_reasons`를
`factortrail_board_login`의 읽기 전용 PostgreSQL(`REPEATABLE READ READ ONLY`, 1500ms)로
읽습니다. `http`로 명시하면 기존 auto_trader HTTP로 되돌립니다. 승인·일시정지·주문 요청 쓰기와
kr swing/signals, 그리고 위에 나열한 나머지 활동 원천은 auto_trader HTTP에 남습니다. `db`
모드에서도 보드 PostgreSQL 풀은 기존처럼 네 가지 직접 읽기 설정을 모두 필요로 합니다.

### 심볼 차트 데이터 출처

업비트·국내·미국의 1시간봉과 일봉은 `FACTORTRAIL_CHART_API_URL`로 설정한
fillwire 차트 API에서 읽습니다. 조회한 시리즈를 API에서 제공하지 않거나 읽을 수 없으면
읽기 전용 board PostgreSQL 풀을 사용합니다. 차트 아래에 현재 봉 출처를 표시하며, HTML과
30초 JSON 폴링은 같은 봉 캐시를 사용합니다.

- **1시간봉**은 확정 분봉을 업비트는 UTC 정각, 국내·미국은 거래소와 세션 구간의 시작에
  맞춰 집계합니다. 구간 끝에서 마지막 봉을 자릅니다. DB는 국내·미국 분봉 evidence
  뷰와 업비트 분봉 표를 읽습니다. KRX 경매 정정이 있으면 반영하고, 업비트 수집
  영수증으로 무체결이 확인된 분은 빈 분으로 인정합니다. 근거가 부족한 봉은 흐리게
  표시하고 피벗 계산에서 제외합니다. 국내 차트는 KRX 정규장 한 시리즈를 사용하고,
  미국 차트는 정규장 한 거래소의 봉을 사용합니다.
- **일봉**은 저장 일봉을 읽고, 완전한 KRX 공식 일봉이 있으면 같은 거래일의 KRX 봉에
  우선합니다. 국내·미국의 거래일과 미국 조기 마감은 AT가 쓰는 XKRX·XNYS 달력
  (`exchange-calendars 4.13.2`, AT의 국내 휴장일 보정 포함)의 2000–2050 스냅샷을
  따릅니다. 달력 범위 밖에서는 세션을 추측하지 않습니다.
- **피벗**은 가격 차트와 같은 봉에서 Go로 계산합니다. 좌우 두 봉의 고가·저가를
  엄격히 비교하고 두 번째 오른쪽 봉의 마감에 확정합니다. 누락·미완성 봉 또는
  세션 경계를 건너뛰지 않습니다. 이어지는 두 최신 확정 봉의 고점·저점이 다르면
  진행 중인 시리즈에만 미확정 후보를 표시합니다. 업비트 예측 채점도 차트 봉을 재사용합니다.
- 차트 DB 조회에는 `hk 8203`의 `kr_candles_1d`·`us_candles_1d`·`krx_official_daily`
  테이블 SELECT, `hk 8865`의 `kr_candles_1m_evidence`·`us_candles_1m_evidence`
  뷰 SELECT, `hk 7788`의 `crypto_candles_1m` SELECT와 `crypto_instruments`의
  `id`·`venue`·`venue_symbol` 열 SELECT가 필요합니다. 업비트 일봉·수집 범위와
  KRX 경매 정정은 `hk 8910`에서 SELECT를 부여합니다. 실제 적용 여부는 배포할 환경의
  보드 역할에서 확인합니다. 권한이 빠져 있으면 해당 자료를 없음 또는 확인 불가로 표시합니다.

### KR industry tab

`GET /industry?market=kr`는 확정 일봉만으로 국내 산업 순위를 보여 줍니다. 값마다 기준 세션 날짜와 근거를 표시하고, 섹터 구성 종목의 확정 일봉이 70% 미만이거나 섹터 매핑이 60% 미만이면 값 대신 `판정 불가`와 사유를 표시합니다. 강도 점수는 AT `invest_sector_strength`(hk 7325)와 같은 산식(동일가중 1·3·6·12개월 수익률의 섹터 간 백분위, 15·25·30·30% 가중)입니다. 토스 열은 당일 등락률 순위 스냅샷이며 우리 순위에 합치지 않습니다. `?sector=<key>`는 구성 종목과 종목 상세 링크를 보여 줍니다.

확정 판정: 일봉은 세션 20:00 KST가 지난 뒤, 같은 종목·세션의 `public.krx_official_daily` 종가(insert-only)가 있고 일봉 종가와 같을 때만 확정입니다. 공식 종가가 없거나 다르면 날짜·저장 시각·수집 구간과 상관없이 확정으로 보지 않습니다(과거 한 날짜만 채워 넣어도 그 날짜의 행만 확정됩니다). 공식 종가는 다음 날 오전에 들어옵니다. 최근 확정 시각을 지난 세 세션 중 매핑 종목의 확정 일봉을 60% 이상 확보한 가장 최신 세션이 기준입니다. 부분 수집일도 직전 세션과 기간 기준일을 계산하는 달력에는 남습니다. 두 확정 종가의 비교(전일 대비, 기간 수익률)는 두 세션의 공식 `listed_shares`가 같을 때만 합니다. 다르면 분할 등으로 가격 기준이 달라진 것으로 보고 `판정 불가 · 가격 기준이 달라`로 표시하며, 일봉이 없는 경우와 구분합니다. 세션 달력은 대형주 30종목 중 18종목 이상에 일봉이 있는 날짜와 유효한 공식 종가가 하나라도 있는 날짜의 합집합입니다(한 시장만 가져온 날도 세션으로 봅니다). 강도 순위는 네 기간(21·63·126·252세션 전과 앵커 3세션)마다 공식 종가와 상장주식수가 맞는 종목이 70% 이상일 때만 나옵니다. 화면은 기간별 비율을 `강도 순위 근거` 줄로 보여 주고, 하나라도 모자라면 순위는 `판정 불가`입니다. 순위를 켜려면 AT 쪽에서 공식 종가를 252세션+앵커만큼 백필해야 하며, 백필이 끝났는지는 이 줄에서 1m·3m·6m·1y가 모두 70% 이상이고 화면에 순위가 표시되는지 확인합니다. 네 기간에서 각각 구성 종목의 70% 이상을 확보한 섹터가 최소 세 개 있어야 순위가 표시됩니다. 그 전에도 상승 비율·대표 종목·구성 종목 표는 계속 표시합니다.

#### Reuse

국내 업종 탭과 `/patterns` 저장 패턴 스크리너가 board reader 역할로 읽는 열과 자료의 상태입니다. 국내 업종 탭의 상태는 2026-12-09 pi에서, 저장 패턴 스크리너 표는 2026-12-15 pi에서 `has_table_privilege`와 `SELECT`로 확인했습니다. AT 마이그레이션은 login/group 역할이 없으면 부여를 건너뛸 수 있으므로 새 환경에서는 같은 확인을 다시 하고, 건너뛴 경우 AT `docs/runbooks/factortrail-postgres-reader.md`의 복구 절차를 따릅니다.

| 표 | 쓰는 열 | 부여 | 상태 |
| --- | --- | --- | --- |
| `public.kr_symbol_universe` | `symbol`, `name`, `is_active`, `sector_id` | hk 7788 | readable |
| `public.symbol_sectors` | `id`, `market`, `source_key`, `name_kr`, `name_en` | hk 8203 | readable |
| `public.kr_candles_1d` | `time`, `symbol`, `venue`, `close`, `ingested_at` | hk 8203 | readable |
| `public.krx_official_daily` | `symbol`, `session_date`, `close_price`, `listed_shares` | hk 8203 | readable |
| `research.toss_sector_ranking_snapshots` | `id`, `market`, `ranking_type`, `duration`, `first_received_at` | hk 7826 | readable (`1d`만 저장) |
| `research.toss_sector_ranking_rows` | `snapshot_id`, `rank`, `name`, `change_rate` | hk 7826 | readable |
| `public.chart_pattern_runs` | `id`, `market`, `timeframe`, `computed_at`, `input_basis_at`, `definition_version` | 기존 부여 | readable (2026-12-15 pi `factortrail_board_login`) |
| `public.chart_pattern_events` | `id`, `market`, `timeframe`, `definition_version`, `symbol`, `venue`, `kind`, `direction`, `state`, `start_at`, `breakout_at`, `breakout_level`, `target`, `stop_tight`, `stop_wide`, `height`, `anchors`, `first_captured_at` | 기존 부여 | readable (2026-12-15 pi `factortrail_board_login`) |
| `public.chart_pattern_stats` | `id`, `run_id`, `kind`, `direction`, `sample_count`, `target_before_tight_stop_rate`, `target_before_wide_stop_rate`, `expectancy_r_tight`, `expectancy_r_wide`, `reasons` | 기존 부여 | readable (2026-12-15 pi `factortrail_board_login`) |

`/patterns` 저장 패턴 스크리너는 `public.chart_pattern_runs`·`public.chart_pattern_events`·`public.chart_pattern_stats` SELECT와 `public.kr_symbol_universe`·`public.us_symbol_universe`의 종목명 열 SELECT가 필요합니다. pi에서는 `factortrail_board_login` 역할에 세 패턴 테이블 SELECT가 이미 부여되어 있음을 2026-12-15 확인했으므로 AT 별도 마이그레이션은 필요하지 않습니다. 새 환경에서는 배포 전에 해당 환경의 board reader 역할에서 실제 적용 여부를 확인합니다. 권한이 없으면 페이지는 저장된 패턴 실행/이벤트 읽기 오류를 표시합니다.

토스 수집기(hk 7827)가 적재하는 섹터 트리 `research.toss_sector_tree_versions`, `research.toss_sectors`, `research.toss_sector_members`와 투자자 순위 `research.toss_investor_ranking_snapshots`, `research.toss_investor_ranking_rows`도 readable입니다. 산업 탭은 섹터 순위 스냅샷과 행을 비교 열에 사용하고, 강도는 AT 산식(hk 7325)을 위 일봉에서 계산합니다.

missing field: 토스 섹터와 `symbol_sectors`에는 공통 id가 없어 이름이 같은 섹터만 비교 열에 짝지어집니다.

### Latest symbol prices and cutoff evidence

Configure `FACTORTRAIL_SCORING_BASE_URL` and
`FACTORTRAIL_RESEARCH_MINUTES_REQUEST_TOKEN` on the board and MCP to issue
`GET /trading/api/research-minutes/latest`. This endpoint uses
`X-Research-Minutes-Ingest-Token` and takes `market`, `symbol`, `venue`,
`session`, and `minutes=30`. It returns the quote and closed minute bars with
per-part statuses, provenance, provider call count, and the remaining range
and request state when the read is partial. MCP exposes this via
`latest_symbol`. The board calls it from a same-origin POST on detail open and explicit refresh.
With the retro upstream configured, the board uses AT's session calendar for
venue and session selection. KR falls back to requesting KRX regular when
the calendar has no active key. US requires a calendar-confirmed listing
venue and active session. Each series keeps its own venue and session.
Board lists continue to use stored data.

Use the board's `회차 컷오프 기준 분봉` link or MCP's
`retro_symbol_minutes` (market, symbol, from, to, RFC3339 cutoff and optional
cursor) to read from the stored retro `get_bars` endpoint. MCP enables the
cutoff tool with the retro upstream configuration. The board offers a
continuation link when the stored result has another page. Only closed bars
whose receipt is proven at or before the cutoff appear in the cutoff data.
Later receipts and later revisions appear under `사후 복원`. A bar with no
provable receipt time is counted as unproven. Retrospective reads do not call
the latest API or recompute a stored score or signal. Authentication and
provider failures are explicit. The original `get_bars` MCP tool remains a
date-range evidence read with the pinned AT contract.

`retro_symbol_minutes`의 원본 읽기가 5,000행 상한에 닿으면 모든 페이지에
`"total": null`과 `unknowns`의 `data`/`incomplete_evidence`,
`total`/`count_unavailable`을 함께 돌려줍니다. 마지막 페이지라도 요청 범위
전체가 아니므로 날짜 범위를 좁혀 다시 읽어야 합니다. 상한에 닿지 않은 응답의
필드는 그대로입니다.

### get_bars 직접 읽기 (autotrader_reads)

`FACTORTRAIL_AUTOTRADER_READS=db`에서는 `retro` 프로필의 MCP `get_bars`와 Upbit 저장 봉을 사용하는 차트 조회·구조 분석, 퀴즈 저장·공개, 거래 계획 기록의 거래량 맥락, 예측·거래 계획 점수 계산이 읽기 전용 PostgreSQL을 사용합니다. 보드의 퀴즈 공개와 점수 계산은 보드 PostgreSQL 풀을 사용합니다. 기본값은 보드 프로필과 보드 PostgreSQL을 함께 설정했을 때 `db`이며, 나머지 경우에는 `http`입니다. `http` 모드는 기존 AT HTTP 경로를 사용합니다. 두 경로 모두 성공한 읽기에서만 봉의 부재를 판정합니다. 잘리거나 실패한 읽기는 차트와 퀴즈의 읽기 오류, 거래 계획의 거래량 맥락 미확인, 점수 계산의 소스 미확인으로 처리됩니다. 별도 chart-api를 설정한 도구와 화면에는 기존 chart-api가 우선합니다.

- KR·US·crypto의 `1d`와 `1m`, `15m`·`1h`·`4h` 집계는 `factortrail_board_login`의 읽기 전용 Postgres에서 `public.*_candles_1m_evidence`, `public.*_candles_1d`, `public.crypto_candles_1m`/`_1d`, `public.upbit_minute_collection_coverage`, `research.kr_auction_minute_revisions`를 한 `REPEATABLE READ READ ONLY` 스냅샷으로 읽습니다.
- 응답은 AT `retro/v1 get_bars` 계약과 같은 envelope와 행 필드를 씁니다: `unknowns`, `missing_data`/`unsupported`/`incomplete_evidence`, `minutes_expected`·`minutes_present`, `coverage_reason`(`no_trade_minutes`·`collection_unproven`), `first_received_at`·`revised_at`·`krx_official_close`, 커서(`next_cursor`)와 `limit`. `5m`·`60m`은 계약 enum에는 있지만 자료가 없어 `data`/`unsupported`로 답합니다.
- `retro` 프로필은 `FACTORTRAIL_STORED_CHART_POSTGRES_DSN`을 읽기 전용 DB로 씁니다(`db` 모드에서 필수). DB 스냅샷을 열 수 없으면 계약 오류(`timeout`·`upstream_unavailable`)로 답하며, 개별 SELECT 실패는 `data`/`upstream_error`(timeout은 `unavailable`) unknown으로 남깁니다.
- 기동할 때 3초 안에 `public`·`research` 스키마 USAGE를 확인하고, `get_bars`가 읽는 9개 표·뷰마다 실제 쿼리의 컬럼을 지정한 0행(`LIMIT 0`) SELECT를 한 번씩 실행합니다. 실패하면 DSN 없이 아래 사유 중 하나와 스키마·표 이름만 출력하고 종료 코드 2로 멈춥니다. 권한이 없어도 다른 경로로 조용히 대체하지 않습니다.

  | 사유 | 뜻 |
  | --- | --- |
  | `connect` | 연결하지 못했거나 3초 안에 답을 받지 못한 경우. 아래 세 사유에 속하지 않는 오류도 여기에 넣습니다 |
  | `schema_usage_denied` | 스키마 USAGE 없음 |
  | `select_denied` | 표 또는 컬럼 SELECT 없음 |
  | `missing_relation` | 스키마·표·컬럼이 없음 |

- `db` 모드의 `GET /healthz`는 같은 점검을 다시 실행합니다(모의 읽기 점검이 켜져 있으면 함께). 동시 요청은 최대 3초 동안 검사 하나를 공유하고 결과는 30초 동안 재사용하며, 실패하면 빈 503입니다. 보드가 PostgreSQL로 Upbit 퀴즈·점수 계산 봉을 읽을 때는 기동 시와 `/healthz`에서 보드 풀의 Upbit 관련 네 관계와 필요한 열을 확인합니다.

회차 없이 GET /symbol?market=kr|us&symbol=<code>를 열면 최신 시세와 해당 세션의 최근 분봉을 표시합니다. 보드의 종목 검색은 코드 또는 이름으로 검색하며, 이름이 여러 종목과 일치하면 선택 목록을 표시합니다. 오늘 움직임 표의 종목명과 코드는 이 최신 상세 화면으로 연결됩니다.

최신 제공처 읽기는 상세 화면 첫 진입 요청이나 최신 시세 새로고침을 눌렀을 때만 실행됩니다. 후보 목록과 오늘 움직임 목록은 제공처 최신 읽기를 호출하지 않습니다. 회차가 있는 상세 화면은 저장 점수와 회차 컷오프 자료를 유지하며, 컷오프 뒤에 수신된 분봉에는 사후 복원을 표시하고 저장 점수에는 반영하지 않습니다. 부분 수신 상태에는 요청 상태와 요청 ID를, 기타 응답에는 제공처 상태를 함께 표시합니다.

The symbol page uses this PostgreSQL reader for its separate, non-scoring
`실시간 RSI(5분) · 참고 · 점수 미반영` block. It reads only today's stored
query per page load or refresh. KR KRX and NTX and US listing venues are
calculated separately. The US lookup uses its stored `session_date`, including
the 20:00 ET trading-day rollover; last receipt time comes from `retrieved_at`.
The result uses closed five-minute buckets and Wilder RSI(14); under 15 closed
buckets shows `계산 대기`, and an empty session shows `오늘 분봉 없음`. The
existing run-stored event stream and a 60-second timer refresh this block
without changing the stored score.

Limit the Redis account to the configured key and stream prefixes with
`GET`, `XREAD`, `XRANGE` and `XREVRANGE` permissions. Each call uses a fresh
connection and a two-second deadline, except the run tail below, whose
deadline extends past its `XREAD BLOCK` wait. Stream reads request at most
1,000 entries per call. The kistape quote reader seeds each stream with
XREVRANGE before it follows it with non-blocking XREAD.

With the board stream prefix `kistape:`, one reader tails the Fillwire
`kistape:kis-trade:kr` mirror. The latest KR board refreshes its movers
section every 15 seconds and shows up to five fresh KRX trades for the
visible symbols already covered by the tape. Each trade shows its exchange
time and the KIS connection environment, 실전 or 모의. The closed-minute chart,
derived changes and stored scores keep their existing data sources. A stale,
missing or non-KRX print supplies no live price. The board neither subscribes to KIS nor requires a change to the
Fillwire subscription budget.

When the readers are configured, `/healthz` checks PostgreSQL with
`SELECT 1` and Redis with a GET on the key prefix followed by `__health__`.
The Redis key may be absent. The probe has a three-second total deadline and
returns an empty 200 or 503. Startup and health errors omit connection details.
The existing board views still use the HTTP scoring source.

### KR swing marker

The kr symbol page shows the auto_trader swing rows for the run's trading day
(KST) in a read-only block. The block lists each row's group (A: the
pre-registered rule, B: breakout only, C: rank-matched control), capture time,
first enterable time, `observing` or `completed` status, and the three rule
conditions with their stored values. Rows for `display_only` symbols carry a
표시 검수용 label. The marker never feeds a score, an order, or any aggregate.

D+1, D+5 and the first-touch result appear on the symbol timeline once AT has
stored them. AT stores the D+1 and D+5 horizon rows one by one while the
signal is still `observing`, so those rows can appear before the signal
completes; the first-touch result waits for completion. A signal with
`capture_after_open: true` and status `observing` shows status `진입 불가`
and the line `포착 <capture time> · 진입 시각 지남 · 종가가 다음 개장(<first enterable time>) 뒤에 확정되어 진입과 결과가 없습니다` instead of the first-enterable line; its three rule conditions and any stored outcomes still show.

The block is shown for kr symbols only and is absent when AT answers that the
symbol has no row for the day. An AT authentication or permission failure, or
any other failure to read the day, is shown as unavailable and states that it
is not a "no signal" answer. The board's own candidate pages do not depend on
this read.

### Chart predictions

차트 예측 기록은 Factortrail이 소유하는 `factortrail` 스키마에만 쓰며, AT 테이블은 읽기 전용 그대로입니다. 쓰기 풀은 `FACTORTRAIL_PREDICTIONS_POSTGRES_DSN`(board DSN과 같은 URL 규칙: 명시적 user·host·database, 질의는 `sslmode`·`sslrootcert`·`sslcert`·`sslkey`만)으로 따로 열며, 읽기 전용 board 풀은 바뀌지 않습니다. 스키마와 역할은 한 번 따로 만들어 두어야 하고, `factortrail migrate`는 역할이나 스키마를 만들지 않습니다. 같은 변수를 두 곳에서 서로 다른 역할로 설정합니다: `factortrail migrate`는 스키마 소유 역할로 실행하고, `factortrail serve`는 소유자가 아닌 역할(스키마 USAGE, 테이블 SELECT·INSERT, identity 시퀀스 USAGE만)로 실행해야 합니다.

- `factortrail migrate`: 내장된 순서 있는 SQL을 파일마다 한 트랜잭션으로 적용하고 `factortrail.schema_migrations`에 기록합니다. 다시 실행하면 0건을 적용합니다. 종료 코드 0 완료, 1 DB 실패, 2 설정 거부.
- `factortrail.chart_predictions`는 추가만 가능합니다. UPDATE·DELETE·TRUNCATE는 `serve` 역할에게 권한이 없고, 트리거도 막습니다(`ENABLE ALWAYS`라 `session_replication_role = replica`에서도 동작). 단 스키마 소유자는 `ALTER TABLE ... DISABLE TRIGGER`로 트리거를 끌 수 있으므로, 이 보장은 **소유자를 제외한 모든 역할**에 대해서만 성립합니다. `created_at`은 DB 시계가 찍으며(같은 예외) 클라이언트 값은 덮어씁니다. `live`는 `cutoff_at = created_at`이고 대상 봉이 닫히기 전에만 기록되며, `blind`는 `cutoff_at <= target_bar_open_at`이고 `cutoff_at < created_at`입니다. `target_bar_open_at`은 UTC 기준으로 `tf`에 정렬되어야 합니다.
- retro 프로필에서 DSN이 설정되면 `chart_prediction_record`, `chart_prediction_list`, `chart_prediction_scores`, `chart_bars_until`, `chart_structure_until`, `chart_annotations`가 등록됩니다. DSN이 없으면 여섯 도구는 목록에도 호출에도 없습니다. 오류는 닫힌 코드(`invalid_argument`, `unsupported_symbol`, `not_configured`, `upstream_unavailable`, `rejected`, `store_unavailable`, `incomplete_history`)로 답합니다.
- `chart_bars_until`은 닫힌 봉(종료 시각 ≤ cutoff)만 돌려줍니다. `UPBIT:BTCKRW`는 AT `get_bars`(crypto `KRW-BTC`), `BINANCE:BTCUSDT`는 `https://api.binance.com/api/v3/klines`(GET만, 고정 호스트, 리다이렉트 없음, 키 없음)에서 읽습니다.
- `chart_structure_until`은 cutoff까지 닫힌 봉(open+duration ≤ cutoff)만으로 구조를 계산합니다: `pivot_len`(기본 2, 1..10)으로 확인된 저항·지지 swing level(방향별 최근 `max_levels`개, 기본 5, 1..5개; `pivot_time`·`confirmed_at`·`broken`·`broken_at`), 마지막 20개 fakeout(한 봉·두 봉, level), 미완화 order block·fair-value gap(방향별 최대 5개; `formed_at`·`zone_lo`·`zone_hi`), 1d·1w trend(마지막으로 닫힌 HTF 봉의 `close_at`), `meta`(`bars_used`·`first_bar_time`·`last_bar_time`·`definition_version` `ft-structure-v2`)를 돌려줍니다. `ft-structure-v2`는 판정을 보드 규칙으로 합니다: swing은 좌우 `pivot_len`개 봉보다 엄격히 높거나 낮고 그 봉들이 빠짐없이 이어질 때만 확정되고(동가, 빈 봉, 주식의 세션 경계는 제외되므로 한 세션이 2봉인 주식 `4h`에는 `pivot_len`과 관계없이 swing level이 없습니다), order block은 `ob-v1`, fair-value gap은 `fvg-v1`의 `untouched`만, fakeout은 보드의 false breakout 신호(꼬리가 level을 넘고 종가가 안쪽)이며 직전 종가가 level 밖이면 `two_bar`, 아니면 `one_bar`입니다. `ft-structure-v1` 결과와는 직접 비교할 수 없습니다. 가격은 정확한 10진 문자열이며 cutoff가 미래면 거부하며, 불완전하거나 부분적인 봉은 `incomplete_history`로 거부합니다. `BINANCE`의 1w는 네이티브 주봉 klines로 읽습니다.
- `chart_annotations`는 보드 차트가 그리는 것을 보드 규칙 그대로 cutoff 시점에서 돌려줍니다(읽기 전용): 확정 pivot(`pivot-v1`, 왼쪽 2·오른쪽 2), order block(`ob-v1`), fair-value gap(`fvg-v1`), 패턴(`pattern-v1`, 넥라인이 있는 규칙은 넥라인 가격 포함), channel(`channel-v1`), false breakout(`fakeout-v1`, 봉·방향별 한 행). 인자는 `symbol`·`tf`·`cutoff`(미래면 거부)와 목록별 상한 `limit`(1..50, 기본 20)이고, 목록은 최신순이며 목록마다 전체 개수(`*_total`)를 함께 돌려줍니다. 가격은 정확한 10진 문자열입니다. 봉은 `chart_structure_until`과 같은 reader에서 읽고, cutoff에 끝나는 보드 차트의 창을 씁니다. `15m`은 upbit·binance만 있습니다(upbit 14일, upbit·kr·us의 `1h` 14일·`4h` 40일·`1d` 180일은 KST 날짜 창이고, binance는 `15m`이 보드처럼 최근 1344칸의 시간 범위라 빠진 봉만큼 적을 수 있으며 `1h` 336개·`4h` 84개·`1d` 180개는 최신 마감 봉입니다). upbit·kr·us는 보드처럼 창 앞 여유 구간(2시간과 봉 1개 중 긴 쪽, `1d`는 14일)의 봉을 pivot·패턴의 이웃으로만 읽습니다. 이 봉은 `bars_used`·`first_bar_time`·목록에 들지 않고, 이 구간에서 빠지거나 불완전한 봉은 거부 없이 뺍니다(읽기 자체가 실패하거나, 채움이 실패해 빠진 창 앞 봉이 있으면 `data_note`로 알립니다). 창 안의 불완전·부분 봉은 `incomplete_history`로 거부합니다. 저장한 선은 읽지 않으므로 운영자가 그린 선의 false breakout은 없습니다. `chart_structure_until`은 `ft-structure-v2`이며 같은 보드 규칙으로 판정하지만, 읽기 창은 요청한 주 타임프레임에서 최대 300개 마감 봉, 1d·1w 보조 타임프레임에서 각각 최대 500개 마감 봉으로 다르고 `pivot_len`(1..10, 기본 2)을 받으며, swing level의 `broken`·`broken_at` 추적 정보와 1d·1w trend를 제공합니다.
- 채점(hk 8836)은 저장하지 않고 읽을 때마다 봉에서 계산합니다. `close_above`는 대상 봉 종가 > level, `close_below`는 종가 < level(같으면 실패), `touch_above`는 고가 ≥ level, `touch_below`는 저가 ≤ level이면 적중입니다. 결과는 `hit`·`miss`·`pending`(대상 봉이 아직 닫히지 않음)·`unknown`(봉이 없거나 가격이 비었거나 AT 분봉 수집 범위가 확인되지 않음)이며 모두 닫힌 사유(`reason`)가 붙습니다. `unknown`은 실패로 세지 않습니다. 분봉 일부만 모인 AT 봉에서는 이미 닿은 `touch`만 적중으로 확정하고 나머지는 `unknown`입니다.
- `chart_prediction_record`와 `chart_prediction_scores`는 국내 주식(`KRX:005930`, `KRX:0167A0`처럼 영문 대문자·숫자 6자리)과 미국 주식(`NASDAQ:NVDA`, `NYSE:KO`, `AMEX:SPY`, 종류주는 `NYSE:BRK.B` 형식)도 지원합니다. 주식은 `tf=1d`만 받고 `target_bar_open_at`은 거래일의 UTC 자정입니다. 예를 들어 `2026-12-29T00:00:00Z`는 두 시장 모두 12월 29일 봉을 가리킵니다. 주말·휴장일·달력 범위 밖의 날짜는 `invalid_argument`로 거절합니다. `live`는 단축장과 마감 변경을 반영한 정규장 마감 시각에 DB의 `created_at`이 도달하면 `rejected · live_timing`으로 거절합니다.
- 주식은 저장한 정규 일봉으로만 채점합니다. 국내는 한국 시각 20시, 미국은 정규장 마감 전까지 `pending · target_bar_open`입니다. 종료 후 저장소 설정이 없으면 `unknown · source_not_configured`, 조회에 실패하면 `unknown · source_unavailable`입니다. 해당 거래일에 완전한 봉이 하나면 채점하고, 중복되거나 불완전하면 `unknown · coverage_unknown`입니다. 봉이 없으면 종료 후 24시간 미만은 `pending · target_bar_not_stored`, 24시간부터는 `unknown · bar_missing`입니다.
- `chart_prediction_scores`는 `chart_prediction_list`와 같은 필터로 행별 결과와 (mode, symbol, tf, author)별 집계(건수·적중·실패·진행·불명, 적중률 = 적중÷(적중+실패), 전체 행의 평균 확률, 채점된 행의 Brier)를 돌려줍니다. 라이브와 블라인드는 합산하지 않고 항상 별도 행입니다. UPBIT 봉은 AT, BINANCE 봉은 Binance 공개 klines에서 읽습니다.
- board의 1h 심볼 차트(업비트·바이낸스)는 DSN이 있으면 이 차트 구간의 예측을 대상 봉 위치에 ▲/▼와 수준 선분으로 표시하고(초록 적중 ✓, 주황 실패 ✗, 속 빈 도형 진행 중, 점선 도형 불명 ?, 점선 선분 블라인드) 아래에 집계 패널을 둡니다. 툴팁에 확률·근거·작성 시각(KST)·구분이 나옵니다. board 프로세스도 같은 변수를 쓰며 예측은 읽기만(`List`) 합니다(그린 선은 아래처럼 추가·해제도 합니다). DSN이 없으면 예측은 아예 그려지지 않습니다.
- 그린 선(hk 8843): `factortrail.chart_lines`(마이그레이션 `0003_chart_lines`)는 운영자가 board 차트에 그린 수평선·추세선·채널을 저장합니다. 점(앵커)은 수평선 1개, 추세선 2개, 채널 3개(앞의 두 점이 기준선, 세 번째 점이 평행선)이며, 시각은 UTC 기준으로 `tf`에 정렬된 봉 시작 시각, 가격은 정확한 10진 문자열입니다. **추가와 해제만** 됩니다: 해제는 새 행이 아니라 `retired_at` 한 열만 바꾸는 UPDATE이며(`serve` 역할의 UPDATE 권한도 그 열뿐), 행 트리거가 그 밖의 모든 변경(다른 열 수정, 두 번째 해제, 해제 취소)을, 문 트리거가 DELETE·TRUNCATE를 막습니다(`ENABLE ALWAYS`). `created_at`·`retired_at`은 DB 시계가 찍고 클라이언트 값은 덮어씁니다. 마이그레이션 `0016_chart_lines_replay_as_of`는 리플레이 선의 기준 시각을 담는 널 허용 열 `replay_as_of`를 더합니다: 2017-01-01 이상, `created_at`보다 이전, 모든 앵커 시각 이하일 때만 값이 있으며 없으면 라이브 선입니다. 리플레이 선도 `created_at`은 서버 시계가 찍습니다. 위 예측 표와 같은 예외로, 스키마 소유자는 트리거를 끌 수 있습니다.
- 그린 선 쓰기 경로: board(업비트·바이낸스 1h·1d 차트, `board.WithChartLines`)와 MCP 도구 `chart_line_save`, `chart_line_list`, `chart_line_retire`(DSN이 있을 때만 등록; 없으면 목록에도 호출에도 없음). 점 찍기는 `chart.js`가 하고(JS가 없으면 그리기 양식이 숨겨진 채 남음), 저장은 `POST /symbol/chart/lines`, 해제는 `POST /symbol/chart/lines/retire`입니다. 두 경로는 board의 기존 규칙을 따릅니다: Cloudflare Access 운영자 신원(서비스 토큰은 GET·HEAD만), 같은 출처 `Origin` 검사, `Referrer-Policy: same-origin`. 폼에는 시각·가격만 있고 작성자·시계는 서버가 정합니다. 오류 코드는 `invalid_argument`, `unsupported_symbol`, `rejected`, `store_unavailable`, `not_found`, `already_retired`입니다. `chart_line_save`의 선택 입력 `as_of`(RFC3339 UTC, 과거, 2017-01-01 이상)는 그 시각 이후에 마감한 봉부터 판단하는 리플레이 선을 만들며, `as_of`보다 뒤의 앵커나 미래·2017-01-01 이전의 `as_of`는 `invalid_argument`로 거부합니다. `chart_line_list`의 선택 필터 `mode=live|replay|all`은 기본 `live`이고(기존 호출자는 리플레이 선을 보지 않음), 각 행은 라이브 선이면 null인 `replay_as_of`를 가집니다. board 그린 선 목록은 리플레이 선을 별도 “리플레이 선” 접이식 구역에 `as_of`를 붙여 보여 줍니다.
- 그린 선 판단(`drawn-v1`): 선의 가격은 앵커 두 점의 시간·가격에서 정확한 유리수로 계산하며(봉 번호에 대해 일차식, channel-v1과 같은 방식), **판단 기준 시각(라이브 선은 `created_at`, 리플레이 선은 `replay_as_of`)이 속한 봉 이후에 마감된 봉**의 종가만 셉니다. 저장 전에 이미 마감한 봉은 운영자가 보고 그린 것이므로 돌파로 세지 않습니다. 리플레이 선을 판단하는 board·연습 차트·거짓 돌파 판정과 목록 필터는 이 기준 시각을 쓰고 실제 저장 시각으로 판단하지 않습니다. 마감 종가만 보고(형성 중 봉은 따로 표시, 같으면 "같음"), 봉이 없거나 가격·분봉 수집 범위를 모르면 불명으로 두고 판단에서 제외합니다. 수평선과 추세선은 방향이 없으므로 위로 마감한 첫 봉과 아래로 마감한 첫 봉을 모두 보이고, 채널은 상단은 위로, 하단은 아래로 마감하는 쪽만 봅니다. 앵커 시각이 이 차트의 봉 시작과 맞지 않는 선은 판단하지 않고 안내만 합니다. 봉이 끊기는 시장(국내·미국)에는 그리기를 열지 않습니다.
- 역할 준비(한 번, 관리자가 실행; 이름과 비밀번호는 자리표시자). 소유 역할은 스키마를 갖고 `migrate`만 쓰며, `serve` 역할은 아래 권한만 가집니다:

  ```sql
  CREATE ROLE ft_owner LOGIN PASSWORD '<owner-password>';
  CREATE ROLE ft_serve LOGIN PASSWORD '<serve-password>';
  CREATE SCHEMA factortrail AUTHORIZATION ft_owner;
  GRANT USAGE ON SCHEMA factortrail TO ft_serve;
  -- 아래는 `factortrail migrate` 실행 후(테이블이 생긴 뒤), 소유 역할이 또는 관리자가 실행:
  GRANT SELECT, INSERT ON factortrail.chart_predictions TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.chart_lines TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.chart_practice_lines TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.position_events TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.chart_practice TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.chart_practice_cup_handle TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.chart_practice_diamond TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.chart_practice_double TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.chart_practice_fakeout TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.chart_practice_channel TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.chart_practice_liquidity_sweep TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.chart_practice_structure TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.chart_practice_top_down TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.chart_practice_top_down_review TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.quiz_questions TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.quiz_items TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.quiz_answers TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.quiz_reveals TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.quiz_grades TO ft_serve;
  -- 정정은 마이그레이션 시드와 운영자 DB 작업으로만 들어가므로 serve에는 SELECT만 줍니다. 정정 도구를 넣는 PR이 INSERT를 다시 줍니다.
  GRANT SELECT ON factortrail.quiz_author_corrections TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.quiz_archive_events TO ft_serve;
  GRANT SELECT, INSERT ON factortrail.criteria, factortrail.criterion_versions TO ft_serve;
  GRANT SELECT, INSERT, UPDATE ON factortrail.rr_record_preferences TO ft_serve;
  GRANT UPDATE (retired_at) ON factortrail.chart_lines TO ft_serve;
  GRANT UPDATE (retired_at) ON factortrail.chart_practice_lines TO ft_serve;
  GRANT USAGE ON ALL SEQUENCES IN SCHEMA factortrail TO ft_serve;
  ```

  마이그레이션 `0034_quiz_drill_step` 적용 후 위 테이블 단위 `SELECT, INSERT` 권한은
  새 `factortrail.quiz_questions.drill_step` 열에도 적용됩니다. 저장된 단계 표시가 있으면
  스키마 롤백은 거부됩니다. 이전 앱 이미지로 되돌릴 때는 확장된 스키마를 유지합니다.

  마이그레이션 `0042_quiz_item_question_hints`는 `factortrail.quiz_items`에 널 허용
  `question text`·`hints text[]` 열과 CHECK(`quiz_items_question_line`·`quiz_items_hints`)를
  더합니다(기본값과 백필 없음). 새 이미지를 올리기 전에 `ft_owner`로 `factortrail migrate`를
  실행해 적용합니다. 열은 기존 테이블 단위 `SELECT, INSERT` 권한에 덮이고 CHECK 함수는 PUBLIC
  기본 EXECUTE로 실행되므로 새 GRANT는 없습니다. 이전 앱 이미지는 새 열이 있어도 그대로
  동작합니다. 다만 이전 이미지는 저장한 질문·힌트를 보여주지 않으므로, `question`에만 물음을
  적은 공개 전 문제는 되돌린 동안 풀거나 공개하지 마세요. 질문이나 힌트가 저장된 행이 하나라도
  있으면 스키마 롤백은 거부됩니다.

  마이그레이션 `0040_quiz_reveal_first_hits`는 `factortrail.quiz_reveals`에 널 허용
  `first_hits jsonb` 열을 더합니다(값이 있으면 객체인 CHECK, 기본값과 백필 없음). 새 이미지를
  올리기 전에 `ft_owner`로 `factortrail migrate`를 실행해 적용합니다. 열은 기존 테이블 단위
  `SELECT, INSERT` 권한에 덮이므로 새 GRANT는 없습니다. 공개할 때 문항별 먼저 닿은 쪽 판정을
  같은 INSERT로 저장합니다(`{"<문항 번호>":{"hit":"target|stop|none"}}` 또는
  `{"<문항 번호>":{"reason":"…"}}`, 판정할 문항이 없으면 `{}`). 이 열 이전에 공개한 행은
  NULL로 남습니다. NULL이 아닌 값(빈 객체 `{}` 포함)이 하나라도 있으면 스키마 롤백은 거부됩니다.

  이미 `ft_serve`를 쓰는 설치는 역할·스키마를 다시 만들지 말고, `factortrail migrate`로 새 마이그레이션을 적용한 뒤 필요한 GRANT만 추가하세요. `0003_chart_lines`에는 위 `chart_lines` GRANT 두 줄(`GRANT SELECT, INSERT ...`, `GRANT UPDATE (retired_at) ...`)을, `0009_practice_rr_preferences`에는 `GRANT SELECT, INSERT, UPDATE ON factortrail.rr_record_preferences TO ft_serve;`를 한 번 실행합니다. `0035_chart_lines_practice`는 새 테이블 `chart_practice_lines`에 대해 `GRANT SELECT, INSERT ON factortrail.chart_practice_lines TO ft_serve;`와 `GRANT UPDATE (retired_at) ON factortrail.chart_practice_lines TO ft_serve;`를 한 번 실행합니다(`TestServeRoleCanDrawAndRetirePracticeLines`가 확인). `0016_chart_lines_replay_as_of`는 기존 테이블 단위 `GRANT SELECT, INSERT ON factortrail.chart_lines`가 새 열 `replay_as_of`까지 덮으므로 새 GRANT가 필요 없고, `factortrail migrate`로 적용하기만 하면 됩니다(`ft_serve`의 INSERT 가능 여부는 DB 테스트 `TestServeRoleCanDrawAndRetireOnly`가 확인). 권한이 없으면 board는 해당 기능을 사용할 수 없습니다.

  `0036_chart_practice_free_anchors` 적용 후 처음으로 봉 사이에 점을 찍은 연습 그림을 저장하면
  스키마 롤백이 거부됩니다. 이전 이미지로 되돌려도 확장된 스키마는 유지합니다.
  이 기능보다 오래된 이미지에서는 봉 사이에 점을 찍은 그림이 표시되지 않습니다.

  `FACTORTRAIL_PREDICTIONS_POSTGRES_DSN`은 `migrate`에는 `ft_owner`, `serve`에는 `ft_serve`의 URL을 줍니다. `ft_serve`에는 DELETE·TRUNCATE·TRIGGER·CREATE 권한을 주지 않고, UPDATE는 `chart_lines.retired_at`과 `chart_practice_lines.retired_at` 두 열에만 줍니다.
- 가격과 확률은 정확한 10진 문자열이며, `context`의 가격도 문자열로 적어야 숫자 손실이 없습니다.
- DB 테스트(`internal/providers/predictions`)는 `FACTORTRAIL_TEST_POSTGRES_DSN`이 있을 때만 돌며, 임시 데이터베이스를 만들어 쓰고 지웁니다. CI의 PostgreSQL 서비스에서 실행됩니다.

### Trade plans

가상 매매 계획(hk 8845)은 `factortrail.trade_plans`(마이그레이션 `0002_trade_plans`)에 추가만 가능하게 기록합니다. `serve` 역할에는 `GRANT SELECT, INSERT ON factortrail.trade_plans TO ft_serve;`를 `migrate` 뒤에 한 번 더 줍니다(시퀀스 권한은 위 `ALL SEQUENCES` 문이 이미 덮습니다). 같은 DSN(`FACTORTRAIL_PREDICTIONS_POSTGRES_DSN`)이 있으면 `trade_plan_record`, `trade_plan_list`, `trade_plan_scores`가 등록되고 board에 `/plans` 페이지와 메뉴 항목 “매매 계획”이 생깁니다.

- 기록: `author_kind`(operator·claude·analyst·rule), `author`, `symbol`, `tf`(채점 봉), `side`, `published_at`(공개 시각 = 컷오프), `source_ref`, 진입 구간 `entry_low`·`entry_high`(정확한 10진 문자열), `entry_rule`(`touch`·`close_back`), `stop`, 목표 1~3개(롱은 오르고 숏은 내려가는 순서), `partial`(`none`·`half_at_t1_then_stop_to_entry`), `expires_at`, `rationale`. `created_at`은 DB 시계가 찍고 `record_mode`는 DB가 계산합니다: `created_at <= published_at + 5분`이면 `live`, 아니면 `retro`입니다(호출자가 줄 수 없고, 줄 값이 있어도 덮어씁니다). `published_at`이 기록 시각보다 5분 넘게 미래이면 거부합니다.
- 채점은 읽을 때 봉에서 계산하며 저장하지 않습니다. `published_at` 이후에 열린 봉만 `expires_at`(또는 지금)까지 씁니다. 상태: `pending`(진입 전·만기 전), `not_triggered`(만기까지 미진입, 또는 `close_back`에서 진입 확정 전 손절가에 닿아 무효), `open`, `stopped`, `target_hit`(`targets_hit`개), `expired_open`(만기에 마지막 종가로 평가), `ambiguous`(한 봉이 손절과 목표에 모두 닿음, R 없음, 따로 셈), `unknown`(결정 전에 필요한 봉이 없거나 가격이 비었거나 일부 분봉만 모임, 손실로 세지 않음).
- 진입가: `touch`는 구간 가장자리(롱 `entry_high`, 숏 `entry_low`)에서 체결하고(구간을 건너뛴 갭은 모델링하지 않습니다), `close_back`은 확정 봉의 종가에서 체결해 위험·R·옮긴 손절가 모두 그 종가 기준입니다. 확정 종가가 이미 첫 목표 이상(숏은 이하)이면 잡을 거래가 없어 `not_triggered`(`close_beyond_first_target`)입니다. `touch`는 구간과 범위가 겹친 첫 봉이 체결하며, 그 봉은 순서를 알 수 없으므로 손절만 닿으면 `stopped`, 손절과 목표가 함께 닿으면 `ambiguous`, 목표만 닿으면 인정하지 않고 계속 `open`입니다. `close_back`은 구간을 건드린 봉(또는 이후 봉)의 종가가 롱은 `entry_high` 위, 숏은 `entry_low` 아래로 돌아오면 그 봉 종가에서 체결하고 판정은 다음 봉부터입니다.
- 체결 뒤: 한 봉이 손절과 다음 목표에 함께 닿으면 `ambiguous`, 손절만이면 `stopped`, 목표만이면 도달(한 봉이 여러 목표에 닿을 수 있음)입니다. `partial=none`은 전량을 마지막 목표에서 정리하고, `half_at_t1_then_stop_to_entry`는 첫 목표에서 절반을 정리한 뒤 남은 절반의 손절을 **다음 봉부터** 진입가로 옮기며 마지막 목표(목표가 하나뿐이면 만기까지)에서 정리합니다. R = (정리가 − 진입가) ÷ (진입가 − 손절가), 숏은 반대이며 부분 청산은 절반씩 가중한 합입니다.
- 분할 진입 사다리(hk 8863): `ladder`는 선택 항목으로, `{price, weight}` 1~5개입니다. 가격은 서로 달라야 하고 `entry_low`~`entry_high` 안(경계 포함)이어야 하며, 비중은 0보다 크고 합이 정확히 1이어야 합니다(예: 오더블록 위 25%·가운데 25%·아래 50%). 사다리는 지정가이므로 `entry_rule`이 `touch`일 때만 받습니다. 저장은 `0004_trade_plan_ladder`가 `trade_plans`에 더한 널 허용 열 `ladder_prices`·`ladder_weights`(numeric[])이며, 사다리가 없는 계획은 두 열이 NULL이고 이전과 똑같이 채점됩니다. 기존 테이블의 열이라 `serve` 역할의 기존 `SELECT, INSERT` 권한이 그대로 덮고 새 GRANT는 없습니다(소유 역할이 `migrate`로 적용). CHECK(`trade_plans_ladder`)가 호출하는 함수 `factortrail.trade_plan_ladder_ok`는 PUBLIC 기본 EXECUTE로 `serve`가 실행합니다(이 파일은 아무것도 REVOKE하지 않습니다). 기록 거부는 Go 검증과 이 CHECK 양쪽에서 같습니다.
- 사다리 채점: 한 단계는 `published_at` 이후 봉이 그 가격을 **통과**할 때(롱은 저가 ≤ 가격, 숏은 고가 ≥ 가격; 첫 체결은 단일 구간과 같게 봉이 구간과 겹쳐야 함) 그 가격에 체결합니다. 한 봉이 단계를 체결하면 단일 구간의 체결 봉처럼 손절만 닿으면 `stopped`, 손절과 목표가 함께 닿으면 `ambiguous`이고 그 봉의 목표는 인정하지 않습니다. 닿지 않은 단계는 0으로 셉니다. `entry_price`는 체결된 단계의 비중 가중 평균가이고 위험·R은 그 평균가 기준 **체결된 부분**의 값입니다(체결 비중을 곱하지 않으며 `filled_weight`를 옆에 보입니다). `half_at_t1_then_stop_to_entry`는 첫 목표 시점에 체결된 평균가로 손절을 옮깁니다(그 아래 단계는 손절이 먼저 닿으므로 더 체결되지 않습니다). 단계가 하나도 안 닿고 만기가 되면 `not_triggered`입니다. `trade_plan_record`가 `ladder`를 받고, `trade_plan_list`가 단계(`ladder`)를, `trade_plan_scores`가 단계별 `ladder_fills`(`filled`, `fill_bar_open_at`)와 `filled_weight`를 보이며 `/plans` 카드에 단계와 체결 비중, 차트에 단계선이 나옵니다. 사다리가 없는 계획의 JSON에는 이 필드들이 없습니다.
- 집계는 (record_mode, author_kind, author, symbol)별 계획·진입·진입률(진입÷(진입+미진입))·결정(`stopped`+`target_hit`+`expired_open`)·승률(R>0 ÷ 결정)·평균 R과 판정 불가·불명·보유·대기 건수입니다. 라이브와 사후 기록은 합산하지 않습니다.
- 맥락 스냅샷: 기록할 때 서버가 `context`(jsonb, 행과 함께 불변)를 계산해 저장합니다. 각 값은 출처·사건 시각·최초 수신 시각을 갖거나 `{unavailable: 사유}`이며 0으로 채우지 않습니다. (a) 플랜 `tf`에서 `published_at` 이전에 닫힌 마지막 봉의 거래량과 그 앞 20봉 평균의 비율(봉이 21개 미만·일부 분봉만 모임·인접하지 않음이면 불가), (b)(c) AT의 `GET /trading/api/research-minutes/market-context`(hk 8849, 저장 우선·없으면 한 번 수집, `as_of = published_at`)에서 받은 펀딩·미결제약정(변화율은 응답 항목 둘 이상일 때)·종목/시장 수급·프로그램 매매·공매도/신용 부분, (d) 시장 온도는 이 API에 부분이 없어 `not_in_market_context_api`입니다. 최초 수신이 `published_at` 뒤인 값(또는 AT가 `backfilled`로 표시한 값)은 `backfilled=true`로 남기되 라이브 구간 계산에서는 빠집니다. AT 엔드포인트가 없거나(404) 설정이 없으면 해당 부분은 `api_missing`, 오류면 `api_unavailable`입니다. 현재 봉 소스가 UPBIT·BINANCE뿐이라 KR 부분은 `market_not_supported`로 기록됩니다.
- 맥락 구간(집계 `context_aggregates`와 `/plans`의 “맥락 구간별 비교”): 펀딩 `lt0`/`ge0`/`na`, 확인 봉 거래량 `below_avg`/`above_avg`/`na`. 라이브 계획의 backfilled 값은 `na`, 사후 기록 계획은 `_backfilled` 접미사를 붙여 따로 셉니다.
- `/plans`는 작성자별 집계, 맥락 구간 표, 계획마다 봉 차트(진입 구간 띠, 손절 점선, 목표 실선, ● 진입, ○ 정리, 결과 배지)를 보여 줍니다. `record_mode`·`author_kind` 쿼리로 거릅니다. DSN이 없으면 페이지도 도구도 없습니다.
- `expires_at`은 `published_at` 뒤 `tf` 봉 한 개가 통째로 들어갈 만큼 뒤여야 합니다(아니면 기록 거부, 이미 있는 행은 만기 뒤 `unknown`/`no_bar_in_window`). 채점은 (심볼, tf)마다 봉을 2500봉 폭 이내 묶음으로 나눠 읽어 오래된 계획이 읽기 한도 밖으로 밀리지 않습니다. 맥락 스냅샷 구성은 공개 후 5분 창이 닫히기 10초 전에 끊고 끝내지 못한 부분은 `unavailable`로 저장합니다(느린 조회 때문에 `live`가 `retro`가 되지 않게).
- 한 계획이 읽는 봉은 최대 2000개(`tf` 기준 `expires_at − published_at`)입니다. 가상 매매 계획의 심볼은 `UPBIT:`·`BINANCE:` 형식만 받습니다.
- DB 테스트(`internal/providers/predictions/tradeplan_db_test.go`)는 `FACTORTRAIL_TEST_POSTGRES_DSN`이 있을 때만 돌며 CI에서 실행됩니다.

### Virtual positions

board 차트에서 연습하는 가상 포지션(hk 8872)은 실제 주문이 아닙니다. 브로커·AT 호출이 없고, 기록은 `factortrail.position_events`(마이그레이션 `0005_position_events`)에 **추가만** 됩니다.

- 권한: `serve` 역할에는 `GRANT SELECT, INSERT ON factortrail.position_events TO ft_serve;`를 `migrate` 뒤에 한 번 더 줍니다(시퀀스 권한은 `ALL SEQUENCES` 문이 덮고, CHECK가 부르는 함수 `factortrail.position_ladder_ok`는 PUBLIC 기본 EXECUTE입니다). UPDATE·DELETE·TRUNCATE는 GRANT가 없어 `serve`에게 거부되고, 문장 트리거 `position_events_append_only`(`ENABLE ALWAYS`)가 소유 역할에게도 거부합니다. 권한이 없으면 board는 포지션 패널을 “불러오지 못했습니다”로 바꾸고 차트는 그대로 그립니다.
  INSERT 트리거 `position_events_stamp`는 `factortrail.trade_plans`도 읽으므로, 모든 INSERT에 대해 `serve` 역할에 그 테이블의 `SELECT` 권한이 필요합니다.
- 이벤트: `open`(방향, 수량 또는 금액, 시장가 또는 지정가 사다리 1~5단·비중 합 1, 선택 `plan_id`), `stop_set`/`stop_moved`, `target_set`, `take_partial`(비율 0~1 미만, 시장가 또는 가격), `stop_to_breakeven`, `cancel_unfilled`, `close`. 모든 이벤트는 작성자(board 로그인 이메일), 서버 수신 시각(`created_at`, DB가 `clock_timestamp()`로 덮어씀), 차트의 시장·심볼·tf를 저장합니다. 서비스 토큰(이메일 없음)은 쓸 수 없습니다. `open` 이후의 이벤트는 같은 심볼의 `open`을 가리켜야 하고 `close` 뒤에는 쓸 수 없습니다(트리거가 CHECK 위반으로 거부).
- 체결은 저장하지 않고 매번 계산합니다. 이벤트 시각 **이후에 열린** 1분봉(차트 API)만 읽습니다. 시장가=다음 1분봉 시가. 지정가 단계=가격에서 체결, 롱은 저가가 가격보다 **낮아야**, 숏은 고가가 **높아야** 하며 닿기만 하면 체결이 아닙니다(시가가 이미 지나 있으면 그 가격에 체결). 손절은 닿으면 손절가에 체결하고, 시가가 이미 손절가를 지났으면 시가에 체결합니다(갭). 일부 청산(지정가)은 가격을 지나야 체결합니다. 손절은 남은 수량 전부를 정리하고 미체결 단계를 취소합니다. 한 1분봉 안에서 목표와 (아래 단계 또는 손절)이 모두 닿으면 순서를 알 수 없으므로 손절·진입을 먼저 처리하고 목표는 인정하지 않으며 그 분봉의 체결에 `ambiguous`를 붙여 화면에 보여 줍니다. 진입과 손절이 같은 분봉이어도 손절이 단계 바깥이면 순서가 분명하므로 모호하지 않습니다.
- 수수료는 체결마다 가격×수량의 0.1%이며 손익과 따로(`fees`, `net`) 보여 줍니다. R은 `손익 ÷ (진입 수량 × (평균 진입가 − 처음 손절가))`, %는 `손익 ÷ 진입 원가`입니다. 1분봉이 미수집이면 그 시각에서 멈추고 이유를 표시합니다(14일 넘는 읽기는 하지 않습니다).
- board: 심볼 차트에 “가상 포지션” 패널(UPBIT·BINANCE만; 그 밖의 시장은 버튼을 숨기고 이유를 표시)과 `POST /symbol/chart/positions`(같은 출처·운영자 이메일 필요). 체결 마커와 대기 단계·손절·목표·평균 진입선이 차트에 그려지고 기존 30초 폴링이 포지션의 변하는 부분만 갱신합니다(양식은 건드리지 않음).
- MCP: 같은 DSN이 있으면 읽기 전용 도구 `position_list`(심볼·position_id·limit)가 등록됩니다. 이벤트와 서버가 계산한 체결·손익을 돌려주고, 차트 API가 없으면 체결은 계산하지 않았다고 말합니다.
- DB 테스트(`internal/providers/predictions/position_db_test.go`)는 `FACTORTRAIL_TEST_POSTGRES_DSN`이 있을 때만 돌며 CI에서 실행됩니다.

### 차트 연습 (hk 8918)

심볼 차트의 **연습 모드**에서 KST 시작 시각을 고르면 해당 봉까지 보입니다. 다음 봉(오른쪽 화살표), 다음 5봉, 끝으로 이동할 수 있습니다. 오더블록과 FVG는 커서까지의 마감 봉으로 다시 계산합니다. 박스를 클릭하면 방향·경계·손절가와 박스에 있는 1차 목표가 입력됩니다. 모든 가격은 저장 전에 수정할 수 있고 관찰 기한은 1–180봉입니다.

`0006_chart_practice`는 기존 Factortrail 쓰기 DSN의 `factortrail.chart_practice`에 계획을 추가합니다. 기준 시각은 커서 봉의 시작 시각이며 저장 시각은 DB가 찍습니다. 마이그레이션 뒤 위의 SELECT·INSERT 및 시퀀스 권한을 부여합니다. AT 데이터는 읽기 전용입니다. `0009_practice_rr_preferences`는 로그인별 연습 거래의 손익비 입력값과 `rr_record_preferences`의 위험 비율·계좌 금액을 저장합니다. `ft_serve`에 위 preferences GRANT도 부여합니다.

하향식 연습을 배포하기 전에 `ft_owner`로 `factortrail migrate`를 실행해 `0015_chart_practice_top_down`을 적용하고 아래 권한을 부여합니다. 기록은 공용 연습 ID 시퀀스를 사용합니다.

```sql
GRANT SELECT, INSERT ON factortrail.chart_practice_top_down TO ft_serve;
GRANT USAGE ON SEQUENCE factortrail.chart_practice_id_seq TO ft_serve;
```

`0017_chart_practice_top_down_review`(hk 9272)는 하향식 연습에 `source`·`session_ref` 열과 추가만 가능한 손절 검토 테이블을 더합니다. 새 이미지를 올리기 전에 `ft_owner`로 `factortrail migrate`를 실행하고 아래 권한을 부여합니다. 새 열은 기존 테이블 권한이 덮고, 검토 id는 같은 공용 연습 ID 시퀀스를 씁니다.

```sql
GRANT SELECT, INSERT ON factortrail.chart_practice_top_down_review TO ft_serve;
```

15분봉 차트와 연습 모드를 배포할 때는 후보 이미지에서 `ft_owner`로 `factortrail migrate`를 실행해 `0037_chart_practice_15m`을 적용한 뒤 이미지를 승격합니다 (run before promote). 이 마이그레이션은 연습 테이블 여덟 개의 시간 단위 CHECK 제약을 넓힙니다. 새 GRANT는 필요 없습니다. 스키마를 유지한 채 이전 이미지로 롤백할 수 있는 시점은 첫 15분봉 연습 기록을 저장하기 전까지입니다. 바이낸스 15분봉 기록이 저장된 뒤에는 이전 이미지가 같은 계정과 종목의 연습 페이지를 읽다가 중단될 수 있습니다. 이때는 15분봉 기록을 읽을 수 있는 이미지로 롤포워드합니다. 15분봉 기록이 하나라도 남아 있으면 down 마이그레이션이 거부됩니다.

차트는 모든 시장에서 4시간 봉을, 업비트·바이낸스에서 12시간 봉(UTC 00:00·12:00)을 보여 주며 두 주기에서도 연습 모드를 씁니다(hk 9143). 업비트 12시간 봉은 12개의 1시간 봉이 모두 완전할 때만 그립니다. KR·US 4시간 봉은 정규장 하루 2개라 피벗·채널·FVG를 만들 수 없어 화면에 그렇게 표시합니다. 새 이미지를 올리기 전에 `ft_owner`로 `factortrail migrate`를 실행해 `0019_chart_timeframes`를 적용합니다. CHECK 제약과 `tf_seconds` 함수만 넓히므로 새 GRANT는 없습니다.

**되돌리기 주의:** 바이낸스 12시간 연습 기록이 하나라도 저장되면, 이전 이미지는 그 기록을 저장한 계정에서, 그 심볼의 재생 시점이 그 기록보다 뒤인 연습 화면(1시간·1일)마다 `integer divide by zero`로 500을 냅니다(다른 계정으로 확인하면 정상으로 보일 수 있습니다). 연습 기록은 지울 수 없고 `0019_chart_timeframes` 되돌리기도 그 행이 있으면 거부하므로, 복구 방법은 새 이미지를 다시 올리는 것(roll-forward)뿐입니다. 그 밖의 새 주기 연습 기록은 이전 이미지에서 오류를 내지 않지만, 12시간 기록과 바이낸스 밖의 4시간 기록은 결과를 제대로 계산하지 못합니다.

이미지를 되돌릴 때는 down 마이그레이션을 실행하지 말고 스키마를 그대로 둡니다. 넓어진 CHECK 제약은 이전 이미지에 영향이 없습니다. 스키마 변경 자체를 없애는 것은 이미지 되돌리기 절차가 아닙니다. 꼭 필요하면 새 이미지에서 실행합니다(`0019_chart_timeframes`의 down 스크립트는 이전 이미지에 없습니다). `0019_chart_timeframes`와 이름순으로 뒤인 모든 마이그레이션의 down 스크립트(`internal/providers/predictions/migrations/down/`)의 거부 조건을 첫 명령 전에 전부 확인하고, 하나라도 걸리면 아무것도 되돌리지 않습니다(down 은 하나씩 따로 커밋됩니다). 뒤인 거래 일지 down 은 거래 일지 평가·대기열이 쓰는 표를 지우거나 바꿉니다. 기록이 없어 거부되지 않더라도, 실행하면 그 기능이 든 이미지는 새것이든 이전 것이든 그 기능을 쓸 수 없게 됩니다. `0019_chart_timeframes`는 4시간·12시간 연습 기록이나 12시간 선·가상 포지션 이벤트가 있으면 거부합니다.

컵앤핸들 지원 이미지로 승격하기 전에 `ft_owner`로 `factortrail migrate`를 실행해 `0007_chart_practice_cup_handle`을 적용하고, 아래 권한을 부여합니다. 새 버전은 박스와 컵앤핸들 테이블을 함께 조회합니다. 컵앤핸들은 기존 연습 기록의 ID 시퀀스를 사용합니다.

```sql
GRANT SELECT, INSERT ON factortrail.chart_practice_cup_handle TO ft_serve;
SELECT has_table_privilege('ft_serve', 'factortrail.chart_practice_cup_handle', 'SELECT')
   AND has_table_privilege('ft_serve', 'factortrail.chart_practice_cup_handle', 'INSERT')
   AND has_sequence_privilege('ft_serve', 'factortrail.chart_practice_id_seq', 'USAGE')
   AS practice_cup_ready;
```

다이아몬드 지원 이미지로 승격하기 전에 `ft_owner`로 `factortrail migrate`를 실행해 `0008_chart_practice_diamond`를 적용하고 연습 기록을 읽고 쓰는 역할에 권한을 부여합니다.

```sql
GRANT SELECT, INSERT ON factortrail.chart_practice_diamond TO ft_serve;
SELECT has_table_privilege('ft_serve', 'factortrail.chart_practice_diamond', 'SELECT')
   AND has_table_privilege('ft_serve', 'factortrail.chart_practice_diamond', 'INSERT')
   AS practice_diamond_ready;
```

`practice_diamond_ready`가 `true`인지 확인한 뒤 이미지를 승격합니다.

다이아몬드 연습의 돌파 진입은 차트 탐지기와 같은 규칙입니다(hk 9880). 저장한 커서 뒤의 마감 봉에서, 종가가 우상단 선 위이고 우하단 선 아래는 아니면 롱 기록이, 우하단 선 아래이고 우상단 선 위는 아니면 숏 기록이 그 종가로 진입합니다. 두 선이 만난 뒤에도 같으며, 종가가 두 선을 모두 벗어난 봉은 방향을 정할 수 없어 다음 봉을 봅니다. 결과는 조회할 때마다 봉으로 다시 계산하므로, 두 선이 만난 봉에서 `돌파 미체결`로 끝났던 저장 기록은 다음 조회에서 다른 결과가 보일 수 있습니다.

이중 바닥·천장 연습을 배포하기 전에 `ft_owner`로 `factortrail migrate`를 실행해 `0010_chart_practice_double`을 적용하고 기존 연습 서비스 역할에 다음 권한을 부여합니다.

```sql
GRANT SELECT, INSERT ON factortrail.chart_practice_double TO ft_serve;
```


`practice_cup_ready`가 `true`인지 확인한 뒤 이미지를 승격합니다.

거짓 돌파 지원 이미지로 승격하기 전에 `ft_owner`로 `factortrail migrate`를 실행해 `0011_chart_practice_fakeout`을 적용합니다. 아래 GRANT는 실제 serve DSN의 역할에 부여합니다(`ft_serve`가 기본 예시). 새 버전은 기존 기록을 조회할 때도 새 테이블을 함께 읽습니다.

```sql
GRANT SELECT, INSERT ON factortrail.chart_practice_fakeout TO ft_serve;
SELECT has_table_privilege('ft_serve', 'factortrail.chart_practice_fakeout', 'SELECT')
   AND has_table_privilege('ft_serve', 'factortrail.chart_practice_fakeout', 'INSERT')
   AND has_sequence_privilege('ft_serve', 'factortrail.chart_practice_id_seq', 'USAGE')
   AS practice_fakeout_ready;
```

`practice_fakeout_ready`가 `true`인지 확인한 뒤 이미지를 승격합니다.

결과는 저장하지 않고 읽을 때마다 커서 다음 봉부터 기한까지 계산합니다. 자동 판정은 재생 커서까지의 봉으로 제한하며, **현재까지 결과 확인**은 해당 기록만 최신 마감 봉까지 확인합니다. 긴 구간과 오래된 기록은 이 동작으로 다시 조회할 수 있습니다. 상승은 고가로 목표, 저가로 접촉·손절을 보고 하락은 반대로 판단합니다. 첫 접촉과 목표의 순서를 같은 봉에서 알 수 없거나 같은 봉에 손절과 목표가 있으면 순서 불명입니다. 미접촉 시각은 기한의 마지막 봉이며 접촉·종가 이탈 시각은 각 수준에 처음 도달한 봉의 시작입니다. 집계율은 판정 완료 건을 분모로 쓰고 진행 중·자료 부족·순서 불명은 분모에서 뺍니다.

### 채널 연습 배포

채널 연습 지원 이미지로 승격하기 전에 `ft_owner`로 `factortrail migrate`를 실행해 `0028_chart_practice_channel`을 적용합니다. 기존 차트 연습 기록 조회에도 새 테이블 권한이 필요합니다. 실제 serve DSN의 역할에 아래 권한을 부여하고 `practice_channel_ready`가 `true`인지 확인한 뒤 이미지를 승격합니다. 예시 역할은 `ft_serve`입니다.

```sql
GRANT SELECT, INSERT ON factortrail.chart_practice_channel TO ft_serve;
SELECT has_table_privilege('ft_serve', 'factortrail.chart_practice_channel', 'SELECT')
   AND has_table_privilege('ft_serve', 'factortrail.chart_practice_channel', 'INSERT')
   AND has_sequence_privilege('ft_serve', 'factortrail.chart_practice_id_seq', 'USAGE')
   AS practice_channel_ready;
```

### 유동성 스윕 연습 배포

후보 이미지의 `factortrail migrate`를 소유 역할로 실행해 `0029_chart_practice_liquidity_sweep`을 적용합니다. 기존 차트 연습 기록 조회에도 새 테이블 권한이 필요합니다. 아래 SQL의 `ft_serve`를 실제 보드 serve DSN 역할로 바꿔 권한을 부여하고, `practice_liquidity_sweep_ready`가 `true`인지 확인한 뒤 이미지를 승격합니다.

```sql
GRANT SELECT, INSERT ON factortrail.chart_practice_liquidity_sweep TO ft_serve;
SELECT has_table_privilege('ft_serve', 'factortrail.chart_practice_liquidity_sweep', 'SELECT')
   AND has_table_privilege('ft_serve', 'factortrail.chart_practice_liquidity_sweep', 'INSERT')
   AND has_sequence_privilege('ft_serve', 'factortrail.chart_practice_id_seq', 'USAGE')
   AS practice_liquidity_sweep_ready;
```

### 구조 연습 배포

구조 연습 지원 이미지로 승격하기 전에 `ft_owner`로 `factortrail migrate`를 실행해 `0033_chart_practice_structure`을 적용합니다. 실제 serve DSN의 역할에 아래 권한을 부여하고 `practice_structure_ready`가 `true`인지 확인한 뒤 이미지를 승격합니다. 예시 역할은 `ft_serve`입니다.

```sql
GRANT SELECT, INSERT ON factortrail.chart_practice_structure TO ft_serve;
SELECT has_table_privilege('ft_serve', 'factortrail.chart_practice_structure', 'SELECT')
   AND has_table_privilege('ft_serve', 'factortrail.chart_practice_structure', 'INSERT')
   AND has_sequence_privilege('ft_serve', 'factortrail.chart_practice_id_seq', 'USAGE')
   AS practice_structure_ready;
```

각 단계 행은 봉 시각·저장 시각과 함께 그 단계까지 확인된 피벗으로 계산한 기대 상태와 규칙 버전을 저장합니다. 채점은 저장된 기대 상태를 쓰므로 이후 차트 구간이 밀려도 기록의 판정이 바뀌지 않습니다.

### 차트 문제 (hk 9182, hk 9290)

작성자가 실제 차트로 문제를 만들고, 운영자가 답하고, 공개 후 문항별로 채점합니다. 저장 위치는 같은 쓰기 DSN의 `factortrail` 스키마이며 마이그레이션 `0012_chart_quiz`가 표 다섯 개(`quiz_questions`, `quiz_items`, `quiz_answers`, `quiz_reveals`, `quiz_grades`)를 만듭니다. 다섯 표는 모두 **추가만** 됩니다: UPDATE·DELETE·TRUNCATE는 `serve` 역할에 GRANT가 없고 트리거(`ENABLE ALWAYS`)가 소유 역할에게도 거부합니다(소유자가 트리거를 끄는 경우는 위 예측 표와 같은 예외). `created_at`은 DB 시계가 찍고 클라이언트 값은 덮어씁니다.

- 문제: `symbol`(`EXCHANGE:TICKER`), `tf`(`15m`·`1h`·`4h`·`12h`·`1d`), `cutoff_at`(운영자가 보는 데이터의 끝, 기록 시각 이전), `outcome_until`(정답을 판단하는 구간의 끝), `mode`(`resolved`는 `outcome_until`이 이미 지나야 함, `live`), `prompt`, 선택 `source_ref`·`round_key`·`request_id`, 문항 1–20개. 정답 전 봉은 `chart_bars_until`에 `cutoff_at`을 주어 읽습니다(`12h` 문제는 `4h` 봉으로 조회합니다. UTC 00:00 또는 12:00 기준의 근거를 인용하면 서버가 연속된 `4h` 봉 세 개를 확인합니다).
- 주식은 `KRX:<영문 대문자·숫자 6자리>`, `NASDAQ:<종목>`, `NYSE:<종목>`, `AMEX:<종목>`(예: `NYSE:BRK.B`)의 **일봉(`1d`)만** 지원합니다. `chart_bars_until`이 반환한 `open_at`을 그대로 `bar_open_at`에 넣습니다. 근거와 정답 지점은 `close_at`이 `cutoff_at` 이하인 완전한 저장 봉이어야 하고 가격은 봉의 저가와 고가 사이여야 합니다. `focus.until`은 `cutoff_at`까지, `focus.from`은 그 시점에서 1500일 전까지 허용합니다. 저장 봉만으로 거래일 누락 여부를 확인할 수 없어 `outcome_guess`는 방향만 묻고 문항과 정답 키의 `first_hit`은 거절합니다.
- 개념 연습: `quiz_question_save`에서 `drill_step`을 지정할 때는 문제마다 같은 개념의 문항을 하나씩 저장합니다. 형태 찾기는 `shape`와 `identify` 문항, 손절가는 `stop`과 `level` 문항(`answer_key.field=stop`), 첫 목표가는 `tp1`과 `level` 문항(`answer_key.field=tp1`)을 사용합니다.
- 문항: `concept`(일반 기술적 분석 용어의 소문자 키), `lecture_tags`(번호, 비어 있어도 됨), `kind`, `answer_key`, `evidence`(근거 봉 시각·가격 1개 이상), `explanation`.
- 답 기한을 쓰려면 새 바이너리 배포 전에 마이그레이션 `0043_quiz_answer_until`을 적용합니다. `quiz_question_save`에서만 선택 항목 `answer_until`(시간대 포함 RFC 3339)을 정할 수 있습니다. 기한은 `cutoff_at`과 저장 시각보다 늦고 `outcome_until` 이하여야 합니다. 서버가 기록한 답의 `created_at`이 기한을 넘으면 `late=true`로 표시하고 공개 때 연습(늦음)으로 채점합니다. 성적에는 공개 전 기한 안에 저장한 마지막 답만 반영합니다. 기한과 같은 시각에 저장한 답도 인정하며 연습 답도 풀 문제 목록에서는 답한 것으로 셉니다.
- 문항의 질문 문장과 힌트(hk 10324): 선택 `question`(앞뒤 공백을 뺀 1~300자, 한 줄)과 `hints`(1~3개, 각각 1~300자, 한 줄). 빈 값·빈 목록·줄바꿈·초과 길이는 문항 번호와 필드 이름을 알려 저장을 거절합니다. 둘 다 공개 전에 `quiz_get`·저장 결과·board에서 읽을 수 있으므로 정답을 적지 않습니다. `identify` 문항은 정답의 개념 키나 한글 이름(개념 연습과 답 입력·공개 화면에서 쓰는 이름 모두, `트랩(함정)`처럼 합친 이름은 각 부분도; 대소문자·공백 무시)이 들어 있으면 거절하고, 다른 `kind`는 검사하지 않으므로 작성자가 책임집니다. board는 저장한 질문을 고정 질문 문장 대신 보이고, 힌트는 접힌 `힌트 보기 (n개)`를 열 때만 보입니다(연 것은 기록하거나 전송하지 않음). `replaces`는 새 저장이 준 값만 담습니다. 두 필드가 없는 문항의 저장과 조회는 `0042` 열이 없는 DB에서도 동작합니다.

| `kind` | `answer_key` | 자동 채점(`grader=auto`) |
| --- | --- | --- |
| `identify` | `{concept, anchors:[{bar_open_at, price?}], tolerance_pct?}` — `tolerance_pct`는 0 초과 5 이하 숫자(JSON 숫자 또는 소수 문자열), 기본 0.5 | 개념이 같고 키의 모든 지점이 같은 `tf` 2봉 이내·가격 허용 오차(기본 0.5%) 안이면 `correct`, 개념만 맞으면 `partial`, 아니면 `incorrect` |
| `level` | `{field, price, tolerance_pct?}` — `field`는 `entry`·`stop`·`target`·`invalidation`·`box_top`·`box_bottom`·`neckline`·`tp1`·`tp2`, `tolerance_pct`는 0 초과 5 이하 숫자(JSON 숫자 또는 소수 문자열), 기본 0.5(예전 키의 문자열 `"0"`은 정확 일치로 유지) | 허용 오차 안이면 `correct`, 아니면 `incorrect` |
| `yes_no` | `{value}` | 일치 |
| `choice` | `{options:[…], correct:[번호…]}` (0부터) | 고른 집합이 정확히 일치 |
| `plan` | `{entry, stop, tp1, tp2?, r?, decision: enter\|wait\|pass, tolerance_pct?:{entry,stop,tp1,tp2}}` | `decision`이 다르면 `incorrect`; 같고 모든 가격이 가격별 허용 오차 안이며 R이 맞으면 `correct`, 아니면 `partial`. R은 `\|tp1−entry\| ÷ \|entry−stop\|`이며 키나 답 자체의 계획에서 계산한 값과 0.1 안이어야 합니다 |
| `free` | `{text?}` | 없음. `claude` 채점만 |
| `outcome_guess` | `{direction: up\|down\|range, first_hit?: target\|stop\|none}`, 항목 수준 `first_hit: {entry, stop, target}` 선언(키가 아니라 항목에 적습니다) | `resolved`만. 방향(키에 `first_hit`이 있으면 함께)이 맞으면 `correct`, 일부만 맞으면 `partial`. 키의 `first_hit`은 작성자가 `outcome_until` 구간을 보고 적은 판단입니다. 항목에 `first_hit`을 선언하면 공개 때 저장된 봉으로 판정합니다: 진입가가 먼저 체결되고, 그다음 봉이 먼저 닿은 손절·목표 중 하나(같은 봉이 둘 다 닿으면 손절), 어느 쪽도 닿지 않으면 `none`입니다. 구간에 저장된 봉이 빠져 있으면 그 부분은 `ungraded`입니다. 봉 조회가 필요한 구간에서 그 종목을 읽을 reader가 설정되어 있지 않으면 공개와 채점 행을 쓰지 않고 실패합니다. 온전한 봉이 없는 구간은 조회 없이 공개되며, 그 부분은 `ungraded`입니다. `live`는 `direction`을 생략할 수 있고 자동 채점하지 않습니다 |

- 답: `answered_by`(`operator`·`claude_for_operator`), 키와 같은 모양의 `answer`, `rationale`(`identify`는 필수). 근거 서술은 자동 채점하지 않고 `quiz_grade_record`의 `claude` 채점으로 남깁니다. 답 하나에 채점이 여러 개면 가장 나중 것이 현재 값입니다.
- 공개: 문제당 한 번입니다. 공개 전에 받은 답은 모두 채점 대상이고, 공개 뒤에 온 답은 저장하되 점수를 주지 않습니다(`ungraded`). 채점은 공개 전에는 기록할 수 없습니다. `outcome_guess` 예상이 없으면 `quiz_reveal`은 경고만 하고 공개합니다. 공개 후 문항마다 저장된 먼저 닿은 쪽 판정이 있으면 `quiz_get`·`quiz_reveal`의 `first_hit_decision`(`hit` 또는 `reason`)과 board의 문장으로 보이고, 이 열 이전에 공개한 문제는 기존 문구를 유지합니다.
- 공개 전 `quiz_get`·`quiz_question_save`·`quiz_answer_record`는 `concept`, `lecture_tags`, `answer_key`, `evidence`, `explanation`, `source_ref`를 돌려주지 않습니다(무엇을 답할지는 `ask`에 있습니다). 그래서 `prompt`나 문항의 `question`에 무엇을 묻는지 적어야 합니다. `quiz_list`의 `concept`·`lecture_tag` 필터는 공개 전 문제도 걸러 주므로, 필터 결과로 그 개념이 들어 있다는 사실은 알 수 있습니다. `quiz_question_save`를 부르는 대화의 도구 호출 내용에는 키가 그대로 보입니다. `quiz_get`과 `quiz_list`의 `author`와 `round_key`는 공개 후 표시되며, `round_key` 검색은 공개된 문제에만 적용됩니다. 공개 전 문제 문구나 보기에는 작성자명을 적지 마세요.
- 작성자(`author`)는 쓰는 쪽 서비스 이름을 소문자로 적습니다(`^[a-z][a-z0-9_-]{1,30}$`, 예: `claude`·`dots`·`muse`). `author`·`writer`·`name`·`unknown`은 자리표시자라 어떤 대소문자로도 거부합니다. 같은 규칙이 새 행의 DB CHECK `quiz_questions_author_name`입니다(`NOT VALID`라 이미 저장된 행은 그대로 둡니다). 마이그레이션 `0027_quiz_author_corrections`는 운영자가 확인한 여덟 문제(6–9는 `muse`, 20–23은 `dots`)의 정정을 `quiz_author_corrections`에 추가 전용으로 넣습니다. 한 행은 id, 저장된 `AUTHOR`, `created_at`, `symbol`, `tf`, `cutoff_at`이 모두 맞을 때만 정정됩니다. 맞지 않는 설치본에서는 아무것도 쓰지 않습니다. `quiz_get`·`quiz_list`의 `author`와 작성자 비교 `quiz_writer_stats`·`/quiz/writers`의 작성자는 가장 나중 정정 값이고, 공개 뒤에만 저장된 값을 `stored_author`로 함께 돌려줍니다. 요청 저장 거절 집계(`quiz_save_refusals`)는 정정 대상이 아니라 거절 당시 입력 값 그대로입니다.
- MCP 도구: `quiz_archive`, `quiz_question_save`, `quiz_answer_record`, `quiz_reveal`, `quiz_grade_record`, `quiz_list`(`round_key`, `concept`, `lecture_tag`, `status`=`answered`\|`revealed`, `archived`, `limit`), `quiz_get`. 오류는 `invalid_argument`, `not_found`, `rejected`, `store_unavailable`입니다. `quiz_reveal`의 `not_configured` 오류는 봉을 읽어야 할 교환소와 설정할 reader를 알려줍니다.
- `quiz_archive`는 고유한 `question_ids` 1~50개를 한 트랜잭션에서 처리하고, 각 번호에 `written` 또는 `unchanged`를 돌려줍니다. 한 건이라도 거절되면 거절된 번호와 사유를 반환하고 전체를 취소합니다. `actor`에는 `quiz_question_save.author`와 같은 이름 규칙 및 Access 매핑을 적용합니다. `action=archived`에는 `repeat`, `outdated`, `operator_request` 중 하나를 `reason`으로 지정합니다. `action=restored`에는 사유를 생략합니다. 선택 항목 `note`는 500자까지 저장되며 도구 응답이나 보드에 표시되지 않습니다.
- 답을 저장했고 아직 공개하지 않은 문제는 `quiz_archive_answer_in_progress`로 보관을 거절합니다. 새 문제 저장에 `replaces`를 지정하면 이전 문제를 `replaced` 사유로 함께 보관합니다. 이전 문제가 없거나 이미 보관됐거나 답한 뒤 공개하지 않았다면 새 문제도 저장되지 않습니다.
- 보드는 풀 문제, 푼 문제, 보관함을 따로 표시합니다. 보관한 문제도 주소로 열고 답하거나 공개할 수 있습니다. 기본 `quiz_list`, 개념 연습의 문제 선택, `quiz-prefill`에는 보관한 문제가 빠집니다. `quiz_list(archived=true)`는 보관한 문제만 반환합니다. 기존 풀이 기록과 통계는 보관 후에도 유지됩니다.
- 국내·미국 주식 일봉 차트는 해당 거래소의 완전한 저장 봉만 현지 거래일로 표시합니다. 휴장일이나 저장 봉이 없는 날은 건너뜁니다. 공개 전에는 `cutoff_at`까지 마감한 봉만 보입니다. 공개 뒤에는 그 뒤부터 `outcome_until`과 현재 중 이른 시각까지 마감한 봉을 최대 1,500개 덧붙입니다. 문제 시점 선은 첫 추가 봉 바로 앞에 놓습니다. 문제 시점이 장중이면 그날 봉도 마감 뒤 공개 구간에 들어갑니다.
- 주식은 문제 시점에서 1,500일 이내의 최근 120개 봉을 표시합니다. 강조 구간과 공개된 근거 중 가장 이른 지점보다 20개 봉 앞까지 필요하면 더 보여 줍니다. 강조 구간에는 시작 이상 종료 미만에 열린 봉만 들어갑니다. 저장 봉이 없는 날은 누락으로 판정하지 않고 채우기를 요청하지 않습니다. 주식은 구조 레이어(`unsupported`)와 `quiz-prefill` 대상에서 빠집니다.
- 퀴즈 차트의 구조 레이어(hk 10043): 퀴즈 차트 `GET /quiz/{id}/chart` 옆의 읽기 전용 경로 `GET /quiz/{id}/layers?revealed=0|1`은 차트 위에 겹쳐 그릴 네 목록을 돌려줍니다. 인증과 문제 조회는 차트 경로와 같고, `revealed`가 문제의 공개 상태와 다르면 409입니다. 다른 파라미터는 읽지 않습니다. 기준 시각은 퀴즈 차트의 문제 시점이고 그 뒤 봉은 읽지 않으므로, 저장 봉이 같으면 공개 전후의 응답이 같습니다. 문항·답·근거·계획·힌트·채점은 응답에 쓰지 않습니다. 봉은 저장 봉만 읽고 채우기를 요청하지 않으며(차트 API가 저장하지 않는 업비트 KRW·바이낸스 `1h`·`4h`는 퀴즈 차트처럼 그대로 읽습니다), 범위는 `chart_annotations`와 같은 보드 차트의 창과 창 앞 여유 구간이고 탐지 규칙도 같습니다.
- 응답은 `{"layers": {"structure": [], "neckline": [], "ob": [], "confirm": []}, "reason": ""}`입니다. 네 목록은 항상 있고 최신순이며 가격은 정확한 10진 문자열입니다. `structure`는 종가 이탈하지 않은 확정 대(major) 피벗으로 고점·저점 각 최대 2개(`label`은 종류별 최신이 `직전 고점`·`직전 저점`, 그다음이 `고점`·`저점`; `price`, `t`=피벗 봉 시작 Unix 초), `neckline`은 넥라인이 있고 거절되지 않은 패턴 최대 2개(`label`=`넥라인`, `price`, `t`=패턴을 확정한 봉의 시작), `ob`는 끝나지 않은 오더 블록 최대 3개(`label`=`오더 블록`, `side`, `top`, `bottom`, `t`=박스 봉 시작), `confirm`은 가장 최근 false breakout 하나(`label`=`확인선`, `price`=확인 봉의 고가(`bull`) 또는 저가(`bear`); 봉 시각·방향·구조 이름은 싣지 않습니다)입니다.
- 레이어가 없으면 네 목록이 비고 `reason`이 `unsupported`(`12h`, 차트 API가 제공하지 않는 종목, 차트 API 미설정), `missing_bars`(창 안에 저장되지 않았거나 불완전한 봉이 있음), `unread`(창의 봉을 읽지 못함), `no_bars`(창에 봉이 없음) 중 하나입니다. 첫 확정 봉보다 앞의 빈 칸은 신규 상장으로 보아 빼고, 여유 구간의 빠진 봉은 그 봉만 뺍니다. 목록이 비었는데 `reason`이 `""`이면 봉은 읽었고 그릴 것이 없다는 뜻입니다.
- 새 이미지를 올리기 전에 `ft_owner`로 `factortrail migrate`를 실행해 `0041_quiz_archive_events`를 적용합니다. 보관 기록은 추가 전용이며 서버가 시각을 찍습니다. 자동 보관이나 초기 데이터는 없고, 보관 기록이 남아 있으면 스키마 롤백이 거절됩니다. `ft_serve`에는 아래의 `SELECT, INSERT`만 부여합니다.

#### 도구가 커넥터에 나타나는 조건

`quiz_*` 도구는 `chart_prediction_record`·`chart_bars_until`과 조건이 같습니다. **`retro` 프로필**(`--profile retro` 또는 `FACTORTRAIL_PROFILE=retro`)이고 **`FACTORTRAIL_PREDICTIONS_POSTGRES_DSN`이 비어 있지 않으면** 등록됩니다. `board` 프로필에서는 같은 쓰기 DSN을 설정하면 퀴즈 평가와 통계 페이지가 열립니다.

#### 작성자 인증과 비교

- `FACTORTRAIL_QUIZ_WRITER_AUDS`는 선택 설정입니다. 쉼표로 구분한 `이름=aud` 목록을 작성합니다. 예제는 `writer-a=example-aud-a,writer-b=example-aud-b`입니다. 각 작성자용 Cloudflare Access 애플리케이션에는 해당 작성자만 통과할 정책을 구성합니다. 서버는 동일 팀이 서명한 assertion의 `aud`가 일치할 때 이름을 설정합니다. `author`를 생략할 수 있고 일치하지 않는 값을 보내면 거절합니다. 작성자용 `aud`는 기존 `FACTORTRAIL_ACCESS_AUD`와 달라야 하며, 기존 운영자 경로의 `author`는 자유 입력입니다. 작성자는 문제 저장, 요청 작성·조회, 근거 차트 조회 도구를 사용할 수 있습니다.
- 저장은 해당 시간 단위의 근거 봉과 `identify` 키의 앵커가 실제 마감 봉인지 확인합니다. 앵커에 가격이 있으면 그 봉의 저가와 고가 사이여야 합니다. `level` 키는 문항이 인용한 봉의 최저가와 최고가 사이여야 합니다. 봉은 차트 API가 설정되어 있으면 차트 API에서, 없으면 `chart_bars_until`과 같은 reader에서 읽습니다: `BINANCE`는 Binance 공개 klines, `UPBIT`는 설정된 retro 저장 봉입니다. 어느 reader도 그 종목을 읽을 수 없으면 `not_configured`입니다. Binance와 Upbit의 2026-07-01~2026-12-31 UTC 기준 시각은 저장하며 `sealed_window: true`와 `sealed_note`를 표시합니다.
- 공개한 문제의 품질 평가는 `quiz_question_rate` 또는 보드 `/quiz`의 문제 페이지에서 저장합니다. 명확성과 유용성은 1~5, 키의 정확성은 `yes|no|partly`, 난이도는 `easy|right|hard`입니다. 메모는 500자까지 적을 수 있습니다. 평가는 추가 기록으로 남으며, 문제와 평가자가 같은 경우 최신 평가만 집계합니다. 보드와 MCP에서 `operator`로 남긴 평가는 동일한 인증 계정의 기록으로 집계합니다.
- `quiz_request_create`에 `concepts`, `market`(`binance` 또는 `upbit`), `date_from`(포함), `date_to`(제외), 작성자별 목표 `count`, `deadline`을 지정합니다. 시각은 마이크로초 단위까지의 RFC3339입니다. 요청 구간은 봉인 기간과 겹칠 수 없습니다. `quiz_request_list`에서 요청 번호를 확인한 뒤 `quiz_question_save`의 `request_id`로 제출합니다. 연결된 문제는 요청의 시장, 기간, 개념, 마감 시각을 충족해야 합니다.
- 보드 `/quiz/writers` 또는 `quiz_writer_stats`에서 UTC 저장 기간과 선택 `request_id`로 비교합니다. 공개된 문제만 작성자별 저장 수, 강의 태그, 중복 비율에 반영합니다. 공개된 문제 중 봉인 기간 건수는 별도로 표시합니다. 검증이 거절된 제출은 작성자를 식별할 수 있을 때 집계합니다. 정답률은 공개 전 문항별 마지막 운영자 답변의 최신 등급 중 채점한 답변을 분모로 합니다. 키 정확도는 최신 평가 중 `yes`의 비율입니다. 중복 비율은 같은 종목과 시간 단위의 다른 문제와 기준 시각 간격이 24시간 이내인 문제의 비율입니다. 비교 기간은 제출 시점에 적용하며 이후의 공개, 답변 등급, 평가도 반영합니다.

배포 순서:

1. `0026_quiz_writers`와 `0027_quiz_author_corrections`가 든 이미지를 준비하고, 승격 전에 `ft_owner`의 DSN으로 `factortrail migrate`를 실행합니다(아직 적용하지 않은 앞 마이그레이션도 함께 적용됩니다). 요청, 요청에 연결된 문제, 평가, 저장 거절 중 하나라도 남아 있으면 이 마이그레이션의 롤백은 거부됩니다.
2. 실제 serve DSN의 역할(`ft_serve`가 기본 예시)에 아래 권한을 부여합니다. 새 ID는 identity 열이라 시퀀스 GRANT는 필요 없습니다.

   ```sql
   GRANT SELECT, INSERT ON factortrail.quiz_questions, factortrail.quiz_items, factortrail.quiz_answers,
       factortrail.quiz_reveals, factortrail.quiz_grades, factortrail.quiz_requests,
       factortrail.quiz_ratings, factortrail.quiz_save_refusals, factortrail.quiz_archive_events TO ft_serve;
   -- 정정은 마이그레이션 시드와 운영자 DB 작업으로만 들어가므로 serve에는 SELECT만 줍니다.
   GRANT SELECT ON factortrail.quiz_author_corrections TO ft_serve;
   SELECT bool_and(has_table_privilege('ft_serve', 'factortrail.' || t, p))
          AND has_table_privilege('ft_serve', 'factortrail.quiz_author_corrections', 'SELECT') AS quiz_ready
   FROM unnest(ARRAY['quiz_questions', 'quiz_items', 'quiz_answers', 'quiz_reveals', 'quiz_grades',
                     'quiz_requests', 'quiz_ratings', 'quiz_save_refusals', 'quiz_archive_events']) AS t,
        unnest(ARRAY['SELECT', 'INSERT']) AS p;
   ```

3. `quiz_ready`가 `true`인지 확인한 뒤 이미지를 승격하고 커넥터를 다시 연결합니다. 1·2를 빠뜨리면 도구는 목록에 보이지만 호출이 `store_unavailable`로 답합니다.

### 내 매매 기준 (hk 9196)

`FACTORTRAIL_PREDICTIONS_POSTGRES_DSN`을 설정하면 `board`와 `retro`의
`/mcp`에 `criterion_save`, `criterion_get`, `criterion_list`,
`criterion_set_state`가 등록됩니다. Board의 `/criteria`는 최신 버전의
개념·시장·모의 계좌·상태를 보여 줍니다. 이 기준에는 봉을 평가하거나
주문을 실행하는 기능이 없습니다.

승격 전에 `ft_owner`의 DSN으로 `factortrail migrate`를 실행해
`0013_criteria`를 적용하고, 서비스 DSN의 역할에 아래 권한을 부여하세요.

```sql
GRANT SELECT, INSERT ON factortrail.criteria, factortrail.criterion_versions TO ft_serve;
GRANT USAGE ON SEQUENCE factortrail.criteria_id_seq TO ft_serve;
```

같은 키로 저장하면 다음 버전이 추가되고, 저장 시각과
`criterion.<key>.v<version>` 전략 ID는 DB에서 정합니다. 상태 변경도
새 버전을 추가합니다. `criterion_get`에 `key`와 선택 항목 `version`을
주면 해당 버전을 조회합니다. 버전을 생략하면 최신 버전을 반환합니다.
`criterion_list`는 키별 최신 버전을, `criterion_set_state`는
`key`와 새 `state`를 받습니다. 상태는 `draft`, `active`, `paused`입니다.

각 기준은 하나의 모의 계좌를 사용합니다. 시장과 계좌의 조합은
`kr` → `kiwoom_mock`, `us` → `kiwoom_mock_us` 또는 `alpaca_paper`,
`binance` → `binance_spot_demo`입니다. `watched_symbols`에 해당 시장의
종목을 하나 이상 넣습니다. 시간봉은 `15m`, `1h`, `4h`, `12h`, `1d`입니다.
선택 조건은 `allowed_structures`(문자열 목록), `min_r`(양수),
`max_bars_between`(양의 정수), `min_box_height_pct`(0 초과 100 이하),
`direction`(`long`, `short`, `both`)입니다. 목표는 양수 목록을 담은
`r_multiple` 또는 `opposite_level`입니다. 위험 예산은 `fraction`
(0 초과 1 이하, 0.01 = 1%) 또는 계좌 통화 기준의 양수 `fixed_amount`입니다.

기준은 자동 생성되지 않습니다. Board에서는 로그인 후 연습 기록의
“이 기록으로 기준 만들기”를 눌러 개념·종목·시간봉을 가져오고, 모의 계좌와
나머지 규칙을 입력해 저장하세요. MCP에서는 다음 두 예시를 각각
`criterion_save`에 전달할 수 있습니다.

국내 거짓 돌파:

```json
{
  "key": "kr-fakeout",
  "concept": "fakeout",
  "markets": ["kr"],
  "watched_symbols": {"kr": ["005930"]},
  "timeframes": ["1h"],
  "conditions": {"min_r": 1.5, "direction": "both"},
  "entry_rule": "close_back_inside",
  "stop_rule": "beyond_extreme",
  "targets": {"kind": "r_multiple", "r_multiples": [1, 2]},
  "risk_per_trade": {"kind": "fraction", "value": 0.01},
  "mock_account": "kiwoom_mock",
  "state": "draft"
}
```

바이낸스 현물 거짓 돌파:

```json
{
  "key": "binance-fakeout",
  "concept": "fakeout",
  "markets": ["binance"],
  "watched_symbols": {"binance": ["BTCUSDT"]},
  "timeframes": ["1h", "4h"],
  "conditions": {"direction": "long", "max_bars_between": 8},
  "entry_rule": "retest",
  "stop_rule": "box_edge",
  "targets": {"kind": "opposite_level"},
  "risk_per_trade": {"kind": "fixed_amount", "value": 20},
  "mock_account": "binance_spot_demo",
  "state": "draft"
}
```

되돌리려면 `ft_owner`의 DSN으로 `factortrail migrate --down 0013_criteria`를
실행하세요. 이 명령은 마지막으로 적용한 마이그레이션이며 두 기준 테이블이
모두 비어 있을 때만 적용됩니다.

### 거래 일지 (hk 9274)

`FACTORTRAIL_PREDICTIONS_POSTGRES_DSN`을 설정하면 board 메뉴에 “거래 일지”가
생기고 `/journal`, `/journal/new`, `/journal/{id}`를 쓸 수 있습니다. 기록은
`factortrail.trade_journal_entries`에 버전 단위로 추가만 되며 최신 버전이
현재 값이고 삭제는 `deleted=true`인 무덤 버전입니다. 저장할 때마다 같은
`entry_id`에 다음 `version`이 추가됩니다. `source`는 직접 작성하면 `manual`,
작성 대기 화면에서 가져오면 `live`·`practice`입니다(아래). R배수, 결과(`win`,
`draw`, `loss`; `|R| < 0.05`는 `draw`), 손익(`pnl`이 비면 가격·수량·수수료로
계산), 수익률은 저장하지 않고 Go에서 계산합니다. 복기 상태는 `draft`,
`written`, `reviewed`이며 “복기 완료”는 `reviewed` 새 버전을 추가합니다.
설정 태그는 `trade_journal_tags`에 소유자별 최대 30개 활성 라벨로 두며,
1–20자이고 `0015`의 고정 근거 키 10개와 겹칠 수 없으며 `retired_at`만
갱신하는 은퇴만 허용합니다.

승격 전에 `ft_owner`의 DSN으로 `factortrail migrate`를 실행해
`0018_trade_journal`을 적용하고, 서비스 DSN의 역할에 아래 권한을
부여하세요.

```sql
GRANT SELECT, INSERT ON factortrail.trade_journal_entries TO ft_serve;
GRANT SELECT, INSERT ON factortrail.trade_journal_tags TO ft_serve;
GRANT UPDATE (retired_at) ON factortrail.trade_journal_tags TO ft_serve;
GRANT USAGE ON SEQUENCE factortrail.trade_journal_entry_id_seq TO ft_serve;
SELECT bool_and(has_table_privilege('ft_serve', 'factortrail.' || t, p)) AND
       has_column_privilege('ft_serve', 'factortrail.trade_journal_tags', 'retired_at', 'UPDATE') AND
       has_sequence_privilege('ft_serve', 'factortrail.trade_journal_entry_id_seq', 'USAGE')
       AS journal_ready
FROM unnest(ARRAY['trade_journal_entries', 'trade_journal_tags']) AS t,
     unnest(ARRAY['SELECT', 'INSERT']) AS p;
```

`journal_ready`가 `true`인지 확인한 뒤 승격합니다. 되돌리기 전에 거래 일지를
켠 보드를 멈추거나 이전 이미지로 되돌린 뒤
`factortrail migrate --down 0018_trade_journal`을 실행합니다. 이 되돌리기는
두 표가 모두 비어 있을 때만 적용됩니다. DB 테스트(`internal/providers/predictions/journal_db_test.go`)는
`FACTORTRAIL_TEST_POSTGRES_DSN`이 있을 때만 돌며 CI에서 실행됩니다.

#### 어시스턴트 평가 (hk 9277)

`0019_trade_journal_assessments`는 일지 항목의 어시스턴트 평가를 추가만
되는 표에 저장합니다. MCP 도구 `journal_list`(읽기)와
`journal_assessment_save`(추가)는 운영자 주소가 정확히 하나일 때만
등록됩니다. 평가는 일지를 고치지 않으며, `/journal/{id}`는 최신 평가를
보여줍니다. 새 이미지를 올리기 전에 `ft_owner`로 `factortrail migrate`를
실행하고 아래 권한을 부여하세요.

```sql
GRANT SELECT, INSERT ON factortrail.trade_journal_assessments TO ft_serve;
```

되돌리기(`factortrail migrate --down 0019_trade_journal_assessments`)는 표가
비어 있을 때만 적용됩니다.

### 거래 일지 작성 대기 (hk 9275)

`/journal/pending`은 일지가 없는 청산 실거래와 결과가 정해진 하향식 연습을
보여줍니다. 실거래는 AT `retro_trades`에서 최근 30일(“더 불러오기”로 30일씩,
최대 365일)을 읽고, 연습은 `chart_practice_top_down`의 본인 기록 전부를 봉으로
판정합니다. 항목의 키는 `source_ref`(실거래 `trade_ref`, 연습 기록 id)이며,
삭제되지 않은 일지나 건너뛰기가 있으면 대기에서 빠집니다.

- “건너뛰기”와 “되돌리기”는 `trade_journal_skips`에 행을 추가만 하며 최신
  행이 현재 상태입니다. 건너뛴 항목은 일지가 아니므로 통계에 들어가지
  않습니다.
- “기록만”은 숫자만 담은 `draft` 일지를 만듭니다. 원본에 최초 손절가가 없는
  실거래는 `initial_stop`을 NULL로 두어 R을 알 수 없음으로 남기고, 작성하거나
  복기하려면 손절가를 입력해야 합니다. 연습 일지는 수량이 없습니다(NULL).
  두 번에 나눠 청산한 연습은 같은 R이 되는 평균 청산가를 저장합니다.
- 고정된 retro/v1 계약에는 손절가 필드가 없어, 지금은 실거래의 손절가를 늘
  직접 입력합니다.
- 조회가 실패하거나 결과가 불완전하면 화면에 알리고 “대기 없음”으로 표시하지
  않습니다.

승격 전에 `ft_owner`의 DSN으로 `factortrail migrate`를 실행해
`0020_trade_journal_skips`를 적용하고 아래 권한을 부여하세요.

```sql
GRANT SELECT, INSERT ON factortrail.trade_journal_skips TO ft_serve;
SELECT has_table_privilege('ft_serve', 'factortrail.trade_journal_skips', 'SELECT') AND
       has_table_privilege('ft_serve', 'factortrail.trade_journal_skips', 'INSERT') AS skips_ready;
```

**되돌리기 제한.** 이 변경 이전의 이미지(hk 9277 이미지 포함)는 `initial_stop`이나 `quantity`가
NULL인 일지를 읽지 못합니다. 어떤 일지의 최신 버전이 그런 상태면 `/journal`
목록 전체(직접 작성한 일지 포함)와 MCP `journal_list`가 실패합니다. “기록만”·“전체 기록하기”나
수량 없는 연습 일지 저장이 이 상태를 만듭니다. 이전 이미지로 되돌리기 전에
`ft_owner`로 확인합니다.

```sql
SELECT count(*) AS unreadable_by_old_image FROM (
  SELECT DISTINCT ON (entry_id) initial_stop, quantity, deleted
  FROM factortrail.trade_journal_entries
  ORDER BY entry_id, version DESC
) e WHERE NOT deleted AND (initial_stop IS NULL OR quantity IS NULL);
```

- `0`이면 이미지만 이전 것으로 되돌립니다. down 마이그레이션은 필요 없습니다.
- `0`보다 크면 **이전 이미지로 되돌리지 않습니다.** 복구는 이 변경 이후의
  코드에서 고친 이미지를 올리는 것(forward fix)뿐입니다. 일지 표는 추가
  전용이고 화면에 삭제가 없습니다. 빈 값을 임의의 숫자로 채우지 않습니다.

스키마까지 되돌리는 `factortrail migrate --down 0020_trade_journal_skips`는
새 보드를 멈춘 뒤에만 실행하며, 건너뛰기 행이 하나도 없고 모든 버전에
손절가·수량이 있을 때만 적용됩니다. `0019_trade_journal_assessments`를
되돌리려면 이 마이그레이션을 먼저 되돌려야 합니다.

### 거래 일지 복기 주기 (hk 9276)

후보 이미지로 `factortrail migrate`를 실행해 `0021_trade_journal_cycles`가
적용되었는지 확인한 뒤, 승격 전에 아래 권한을 서비스 DSN의 실제 역할에
부여합니다. 역할 이름이 다르면 `ft_serve`를 해당 이름으로 바꿉니다.

```sql
GRANT SELECT, INSERT ON factortrail.trade_journal_cycles TO ft_serve;
```

서비스 DSN으로 접속해 다음 조회의 `journal_cycles_ready`가 `true`인지
확인한 뒤 승격합니다. 이 권한으로 `/journal/analysis`가 복기 주기를 읽고
규칙 변경과 마감을 추가합니다.

```sql
SELECT has_table_privilege(current_user, 'factortrail.trade_journal_cycles', 'SELECT')
   AND has_table_privilege(current_user, 'factortrail.trade_journal_cycles', 'INSERT')
   AS journal_cycles_ready;
```

### 거래 일지 계획 배포

후보 이미지의 `factortrail migrate`로 `0031_trade_journal_plans`를 적용합니다.
`ft_owner`로 권한을 부여할 때 `ft_serve`를 서비스 DSN에 설정한 실제 역할 이름으로 바꿉니다.

```sql
GRANT SELECT, INSERT ON factortrail.trade_journal_non_entries TO ft_serve;
```

서비스 DSN으로 다음을 조회해 `journal_plans_ready`가 `true`인지 확인한 뒤 승격합니다.
기존 일지 목록과 MCP `journal_list`도 미진입 표를 읽습니다.

```sql
SELECT has_table_privilege(current_user, 'factortrail.trade_journal_non_entries', 'SELECT')
   AND has_table_privilege(current_user, 'factortrail.trade_journal_non_entries', 'INSERT')
   AS journal_plans_ready;
```

### 거래 일지 계획 되돌리기

이전 이미지도 `0031_trade_journal_plans` 적용 후 일지 행을 읽을 수 있습니다.
모든 버전에는 진입가가 필요하며 분할 계획의 가격과 비중은 계획에
별도로 저장됩니다. 운영자 메타데이터가 있는 일지에 이전 이미지가 새 버전을
추가하면 DB에서 거절합니다. 해당 일지를 수정하려면 `0031_trade_journal_plans`를
지원하는 이미지를 사용합니다.

스키마까지 되돌리려면 새 이미지의 읽기와 쓰기가 모두 중지된 상태에서
`factortrail migrate --down 0031_trade_journal_plans`를 실행합니다.
계획·잠금·운영자 복기·미진입을 기록한 뒤에는 이 명령이 트랜잭션을 중단합니다.

### Run-stored events

Each market with connected SSE clients gets one shared tail of the
`scoring:runs:<market>` stream, read with `XREAD BLOCK` (up to 30 seconds a
call) through the same stream prefix. The tail pins `$` to the stream's last
id once at startup via `XREVRANGE`, then keeps that concrete cursor in
memory across `BLOCK` gaps and error backoffs, and stops when that market's
last client disconnects. A failed round backs off from 1 to 30 seconds and
retries; the database behind the board stays authoritative and the board
never writes to Redis.
The `run` event contains `market`, `run_id`, `cutoff_at`, and `trigger_kind`
(`change` or `schedule`). The SSE ID is `run_id`. The stream flushes each
event and sends a comment heartbeat every 20 seconds. The verified Access
assertion's expiration ends the stream. Reconnecting goes through Access
again. Without a configured Redis stream source the board still serves, and
`/events` answers 503 so the page reports live updates as disabled.

The local `run-notice.js` uses native `EventSource`. On a `run` event for the
visible market it refetches that run through the board route with `prev_run`
set to the displayed run and swaps the rows, the session heading and
headline, the run picker, the board tabs, and the board tools, then shows
**갱신: \<변경·정기\> \<cutoff KST\>**. Each ranked row carries its rank
movement against the previous run (▲n / ▼n / 신규 / 유지) rendered by the
server; unranked rows carry no span. An event that arrives mid-refresh is
queued and applied next, so a burst ends on the newest run. Every stream open
also compares the latest stored run with the displayed one and banners a
newer id, recovering runs stored while the stream was down. Pinned pages and
symbol details do not open a stream. The page shows a disconnected message
during retries, a **실시간 갱신 꺼짐** note while the feed is disabled, and
reconnects with backoff up to 60 seconds. A failed refresh falls back to the
**새 회차** banner, which links to the new run. There is no polling: the
fragment endpoint below only serves direct fetches.

### Verify through the Cloudflare tunnel after deploy

1. Open `https://<configured-board-host>/?market=kr` using the deployment's
   `FACTORTRAIL_PUBLIC_HOST` and sign in through Cloudflare Access. Open browser
   DevTools → Network, enable **Preserve log**, and reload with the run picker
   on the latest run. Inspect the `events?market=kr` request. Confirm it stays
   open with HTTP 200 and `Content-Type: text/event-stream`.
2. Confirm that heartbeat comments reach the browser about every 20 seconds,
   including through at least 110 seconds of inactivity. The EventStream tab
   can omit comments. In that case, run this in the console of the signed-in
   tab, wait for the timestamps, then run `probe.abort()` to close the probe.

   ```js
   const probe = new AbortController();
   const response = await fetch("/events?market=kr", {signal: probe.signal});
   const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
   (async () => {
     while (true) {
       const {value, done} = await reader.read();
       if (done) break;
       console.log(new Date().toISOString(), JSON.stringify(value));
     }
   })().catch(error => { if (error.name !== "AbortError") console.error(error); });
   ```

3. Open the displayed run by ID in a second tab and a symbol detail from that
   run in a third. Arrange for a new AT run to be stored and published to the
   `scoring:runs:<market>` stream. Confirm the first tab swaps to the new run
   without a reload — rows, heading, headline, picker and tabs — shows
   **갱신: …**, and marks changed rows with rank deltas. Confirm the pinned and
   symbol tabs still display their original run.
4. Switch the first tab to **Offline** in DevTools and wait for the
   disconnected message. Restore **No throttling** and confirm the stream
   reconnects without a page reload.
5. To verify the disabled feed, point the board at a Redis without the stream
   prefix and reload. Confirm the **실시간 갱신 꺼짐** note, an `events`
   response of 503, and a normally rendered board. Restore the stream prefix
   and reload. During the next shiftgate slot rotation, confirm the original
   stream closes and the replacement connects without a page reload.

## Retro tools

The `retro` profile serves twelve read-only tools from the pinned contract
and the read-only `holdings` tool. Each contract tool is named after its
`operationId`, takes that operation’s query parameters and calls it once.

| Tool | Operation |
| --- | --- |
| `retro_day` | `GET /trading/api/retro/v1/retro_day` |
| `retro_symbol` | `GET /trading/api/retro/v1/retro_symbol` |
| `retro_funnel` | `GET /trading/api/retro/v1/retro_funnel` |
| `retro_scoreboard` | `GET /trading/api/retro/v1/retro_scoreboard` |
| `retro_positions` | `GET /trading/api/retro/v1/retro_positions` |
| `mock_experiments` | `GET /trading/api/retro/v1/mock_experiments` |
| `mock_round_trips` | `GET /trading/api/retro/v1/mock_round_trips` |
| `get_bars` | `GET /trading/api/retro/v1/get_bars` |
| `data_gaps` | `GET /trading/api/retro/v1/data_gaps` |
| `retro_trades` | `GET /trading/api/retro/v1/retro_trades` |
| `retro_decisions` | `GET /trading/api/retro/v1/retro_decisions` |
| `retro_timeline` | `GET /trading/api/retro/v1/retro_timeline` |
| `holdings` | `GET /trading/api/holdings` |

Contract tool schemas are closed: an argument that is not a contract parameter (a
URL, a path, an operation name) is refused before any upstream request. The
upstream response is returned as the tool's structured content, and as its
text content, without change: a decimal string such as `"1.2300"` stays a
string, an integer above 2^53 is not rounded, a trailing zero in a JSON number
is kept and `null` stays `null`.

### 모의 거래 DB 읽기 활성화 전 점검

1. 전환 전에는 `FACTORTRAIL_AUTOTRADER_READS=http`를 명시합니다. 이 값을
   비워 두면 `FACTORTRAIL_BOARD_POSTGRES_DSN`이 설정된 경우 DB가 선택됩니다.
2. retro 서비스가 사용할 `FACTORTRAIL_BOARD_POSTGRES_DSN`으로
   `factortrail preflight`를 실행합니다. 명령은 소스 스위치와 관계없이
   해당 로그인의 `review` 스키마 USAGE를 먼저 확인한 뒤
   `review.mock_strategy_orders`와 `review.zone_ladder_mock_candidates`에서
   운영 쿼리의 컬럼을 지정한 0행 SELECT를 실행합니다. `preflight ok`와 종료 코드
   0을 확인합니다. `schema_usage_denied`는 스키마 USAGE가 필요하다는 뜻입니다.
   `select_denied`에 표시된 테이블 또는 컬럼은 권한 담당자에게 전달하고 점검을
   다시 실행합니다.
3. `db`로 전환하기 전에 `FACTORTRAIL_STORED_CHART_POSTGRES_DSN`을 설정합니다.
   이 값은 retro DB 모드의 별도 기동 전제입니다. 모의 읽기 preflight는
   `FACTORTRAIL_BOARD_POSTGRES_DSN`의 권한만 확인합니다. 저장 차트 DSN의 읽기
   권한은 `db` 모드로 기동할 때
   [get_bars 읽기 점검](#get_bars-직접-읽기-autotrader_reads)이 확인합니다.
4. 점검이 통과하면 retro 서비스의 소스를 `db`로 전환하고 `GET /healthz`의
   빈 200 응답을 확인합니다. `db` 모드에서는 동시 요청이 최대 3초 동안 검사
   하나를 공유하고, 완료된 성공 또는 실패 결과는 30초 동안 재사용합니다. 검사
   대상은 저장 차트 DSN의 `get_bars` 읽기와, DB mock reader가 활성화된 경우
   모의 읽기입니다. 점검에 실패하면 빈 503을 반환합니다. HTTP로 롤백하면 기존의
   빈 200 응답으로 돌아갑니다.

보드도 DB에서 모의 거래를 읽을 때 `FACTORTRAIL_BOARD_POSTGRES_DSN`의 로그인에
위 스키마 USAGE와 두 테이블의 조회 컬럼 SELECT 권한이 필요합니다. 보드가 사용할
로그인으로 `factortrail preflight`를 실행해 같은 권한을 확인합니다. 보드는 시작할
때 이 점검을 한 번 실행합니다. 실패하면 점검 오류를 로그와 Sentry에 남기고 DB
읽기 설정을 유지한 채 시작합니다. 보드의 `/healthz`는 기존 점검을 사용합니다.

### 실시간 보유 종목

`holdings`는 `FACTORTRAIL_RETRO_BASE_URL`의 호스트에서
`GET /trading/api/holdings`를 읽습니다. 운영자 인증이 설정된 Retro 프로필에서
기존 `X-Retro-Read-Token`을 사용합니다. `market`은 `kr`, `us`, `crypto` 중
하나이며 기본값은 `kr`입니다. `symbol`로 종목 하나를 조회할 수 있습니다.
영문 코드는 대소문자 구분 없이 받으며, `crypto`의 `BTC`는 `KRW-BTC`로 조회합니다.

보유 조회 제한 시간은 25초입니다. `read_at`은 AT 조회 시각이며
`cache_age_seconds`는 캐시 경과 시간입니다. 경과 시간을 알 수 없으면 `null`입니다.
금액과 수량은 십진 문자열로 반환되고, 미확인 값은 `null`입니다.
계좌는 `계좌 1`, `계좌 2`처럼 표시되며 `source`는 `broker`, `manual`, `unknown` 중 하나입니다.
`status: "error"`와 `positions: null`은 해당 계좌의 잔고를 조회할 수 없음을 나타냅니다.
현재가 조회만 실패하면 보유 수량과 평단을 반환하고 `error_class: "price_unavailable"`을 표시합니다.
형식이 잘못되었거나 종목 코드 또는 수량 필드가 빠진 항목은 `skipped`로 집계됩니다.

일반 국내 종목 차트는 렌더링 후 보유 평단선을 별도로 읽습니다. 평단선에는 수동 기록을 구분해 표시하고,
차트 옆에서 조회 시각(KST), 캐시 경과 시간, 조회 실패 또는 일부 조회 상태를 확인할 수 있습니다.
보유 조회가 실패해도 봉과 가격 갱신은 유지됩니다.

### Provider

`internal/providers/autotrader` is the only package that calls the upstream.
It does not import the MCP server, so a CI job can run the pinned client
against another provider. Its client is generated from the pinned contract;
the hand-written layer around it:

- takes the base URL from configuration only, and sends the token only as the
  `X-Retro-Read-Token` header, on every call;
- gives each call a timeout (15 seconds by default) and honours cancellation;
- does not follow redirects (a `3xx` is a failure and the redirect target never
  sees the token) and refuses a response body over 4 MiB;
- maps an upstream failure to a contract error code with the contract's fixed
  message (`401` to `auth_missing` or `auth_invalid`, `403` to `scope_denied`,
  `404` to `feature_off`, `422` to `validation_error`, `503` to `timeout`,
  `upstream_unavailable` or `schema_mismatch`; a transport failure, an
  oversize body, a redirect or any other status to `upstream_unavailable`; a
  `200` body that is not one JSON object to `schema_mismatch`). The upstream
  body is read only to choose among the codes the contract allows for that
  status and is never copied into an error, a log line or a tool result.

### Pinned contracts

auto_trader owns the HTTP contracts (`contracts/retro/v1/openapi.yaml` and
`contracts/candidate-scoring/v1/openapi.yaml` there). This repository keeps a
pinned copy of each under `contracts/autotrader/`, with its synthetic
examples, and `contracts.lock.json` records the source repository, source
commit, source paths and the sha256 of every file.
`TestPinnedContractMatchesLock` fails when any pinned file differs from the
lock, or a file is added to or removed from an examples directory.

The generated client `internal/providers/autotrader/client.gen.go` covers the
retro/v1 contract only and is committed. The `verify` job regenerates it and
fails when the result differs from the committed file. The generator is
`oapi-codegen` v2.8.0, pinned as a Go `tool` dependency in `go.mod` and run by
the `go:generate` line in `internal/providers/autotrader/generate.go`. The
generated response models do not carry the envelope fields of the spec's
`allOf` responses; the provider does not use them and returns the raw JSON
instead. The candidate-scoring v1 board reads use the hand-written types in
`scoring_types.go`, extended from the pinned candidate-scoring spec; the
decoder ignores unknown fields so a compatible upstream extension still
decodes.

### Updating a pinned contract

Do this for every new auto_trader commit this service should follow. It never
happens by following auto_trader's main branch. Repeat per contract entry
(`retro-v1`, `candidate-scoring-v1`).

1. In an auto_trader checkout at the new commit `<sha>`, copy
   `contracts/<area>/v1/openapi.yaml` over
   `contracts/autotrader/<area>/v1/openapi.yaml`, and
   `contracts/<area>/v1/examples/*.yaml` into
   `contracts/autotrader/<area>/v1/examples/` (remove files that no longer
   exist there).
2. Edit `contracts.lock.json`: set that entry's `source_commit` to `<sha>` and
   refresh the `sha256` of the spec and of every example (`sha256sum <file>`),
   adding or removing example entries to match.
3. For `retro-v1`, run `go generate ./internal/providers/autotrader` and
   commit the changed `client.gen.go`. For `candidate-scoring-v1`, extend the
   hand-written types in `scoring_types.go` to the new schema fields instead.
4. Run `go test ./internal/providers/... ./internal/mcp/... ./cmd/factortrail/...`.
   A new, renamed or removed operation or parameter fails the profile and
   input-schema tests until the tools follow the contract.

Only synthetic data may enter the pinned copy. Nothing derived from real
trades, accounts or symbols belongs in this repository.

## Observability

Three outputs, each optional except the logs. None of them carries a request
header, token, cookie, query string, email address or JWT.

### Logs

Logs are JSON, one object per line, on standard output (`slog` JSON handler).
Event names and existing fields are kept from the text form: `serve.start`,
`serve.stop`, `auth.rejected`, `auth.mcp_reader_admitted` and the SDK's own lines. `serve.start` adds
`metrics_addr` (the bound loopback address, empty when the metrics listener is
off) and `sentry` (whether reporting is on).

### Response headers

Every response on the main listener carries `X-Request-Id`. A client may send
its own id; it is kept when it is 8 to 64 letters, digits or hyphens, and
replaced by a generated one otherwise. A response whose request ran board
stages also carries `Server-Timing`, with one `dur` in milliseconds per ended
stage (`auth`, `scoring.runs`, `scoring.run`, `scoring.symbol`, `chart.bars`, `chart.pivots`, `render`). The
id is the `request_id` tag of the Sentry transaction. `board-measure` reads
both (see [Board observability](board-observability.md)).

### Metrics

With `FACTORTRAIL_METRICS_ADDR=<loopback IP>:<port>` a second listener serves
`GET /metrics` in Prometheus text format and nothing else. Without it no such
listener is opened, and `/metrics` on the main listener is `404`. The metrics
listener has no authentication, so the address must be a loopback IP literal:
`127.0.0.1` or `::1`, never `localhost`, `0.0.0.0` or an empty host.

| Metric | Labels | Meaning |
| --- | --- | --- |
| `factortrail_http_requests_total` | `route`, `class` | requests on the main listener |
| `factortrail_http_request_duration_seconds` | `route` | time to serve a request |
| `factortrail_http_response_size_bytes` | `route` | response body size |
| `factortrail_request_stage_duration_seconds` | `stage` | time of one child operation of a request: `auth`, `scoring.runs`, `scoring.run`, `scoring.symbol`, `chart.bars`, `chart.pivots`, `render` (board) |
| `factortrail_mcp_tool_calls_total` | `tool`, `result` | calls of the profile's tools; `result` is `ok` or `error` |
| `factortrail_mcp_tool_duration_seconds` | `tool` | time of a tool call |
| `factortrail_upstream_requests_total` | `operation`, `outcome` | calls to auto_trader; `outcome` is `ok` or the contract error code |
| `factortrail_upstream_request_duration_seconds` | `operation` | time of an upstream call |

Label values come from fixed sets: on the MCP profile `route` is `/mcp`,
`/healthz` or `other`; on the board profile it is `/`, `/symbol`, `/run-notice`,
`/events`, `/mcp`, `/healthz`, `/assets` (all static files) or `other`. `stage` is one
of the five board stages above, or `other`. `class` is the status class (`2xx`, `4xx`, ...); `tool` is one of the retro tools, `board_page` or `other`, and `operation` is one of the
retro contract operations or `other`; `outcome` is `ok`, one of the eight contract
error codes or `other`. No path, token, email or user input is a label. The
standard Go and process collectors are not registered.

### Error reporting (Sentry)

Reporting is on only when `FACTORTRAIL_SENTRY_DSN` is set. When it is unset,
no Sentry client is created and nothing is sent, even if the environment
carries `SENTRY_DSN`. The release is the build revision (the same value
`factortrail version` prints). The MCP profile sends no traces (sample rate
`0`). The board profile sends one transaction per request, see
[Board observability](board-observability.md). The SDK does not send default
personal data.

Reported events:

- a panic in a request handler, reported with the panic value's type only (the
  client gets `500` with no detail);
- a `5xx` response on the main listener, tagged with its fixed route;
- an upstream failure, tagged with the operation and the contract code, except
  `validation_error` and `feature_off`, which are counted in the metrics but
  not reported;
- on the board profile, one transaction per request (not `/healthz`), named
  by method and route template, with `auth`, the scoring reads and `render` as
  child spans. Each span carries integer `queries` and `rows`, and the
  transaction carries the status and the body size.

Before an event leaves the process, `BeforeSend` (and `BeforeSendTransaction`
for a transaction, which also scrubs span names, tags and string data) removes:

- every request header except three diagnostic ones: `Content-Type`, only
  from a fixed set (`application/json`, `text/event-stream`); `Content-Length`,
  only as at most seven digits; and `MCP-Protocol-Version`, only as a
  `YYYY-MM-DD` date. A kept header whose value fails its check is dropped too,
  because header values are client-controlled and a pattern cannot tell a media
  type from a credential. The list fails closed: a client address, proxy chain, user
  agent or credential is dropped because it is not named, so a new header never
  leaks by default. Also removed: the request environment, cookies, query
  string, body and URL;
- the user identity and the server name;
- breadcrumbs and extra data.

It then replaces, in every message, exception value and tag, each JWT, each
email address and each configured literal (the token file path, the upstream
base URL, the public host, the Access team domain and audience, and the
allowlisted emails) with `[redacted]`.

### Privacy rule

Nothing that identifies a person, a host or a credential belongs in this
repository, in a test fixture or in a log line. Tests use synthetic values
only, and they assert that those values are absent from the scraped metrics,
the event JSON and the log output.

### Out of scope for this change

- creating the Sentry project and the DSN (operator);
- the NCP scrape configuration (prom-agent, alloy) and log collection;
- deployment (hk 3820).

## Release policy

- CI (`.github/workflows/ci.yml`): job `verify` passes only when `checks`,
  `race-board` and `race-rest` all passed. `checks` runs gofmt, `go vet`, a
  regeneration check of the provider client (`go generate`, then fail on any
  difference), `go build` and a container build with a smoke check of the revision
  label. The two race jobs run every test once under `go test -race`;
  `internal/board` is dealt out over parallel jobs by `scripts/ci/test-shard.sh`.
  Job `secrets` runs a secret scan. `verify` and `secrets` are required checks.
- Image: `ghcr.io/mgh3326/factortrail:sha-<commit>`, built by
  `.github/workflows/publish.yml` for commits on `main` only, with the GitHub
  token and nothing else. The image is static, runs as a non-root user and
  carries the `org.opencontainers.image.revision` label.
- Review and approval: `.mergewake/policy.yaml` marks the auth, MCP profile
  and tool surface, upstream, entrypoint, config, deploy, image, workflow,
  policy and dependency paths as blocking. Deploy approval covers auth,
  configuration, the service entrypoint, deployment files, the Dockerfile,
  the publish and promotion workflows, and predictions schema migrations
  (`internal/providers/predictions/migrations/**`): before approving such a
  promotion, run `factortrail migrate` as `ft_owner` from the candidate image
  digest named in the hold summary (each binary embeds its own migrations, so
  the deployed image would report success without applying the new one), then
  confirm the new version is listed in `factortrail.schema_migrations`.
  For `0021_trade_journal_cycles`, also follow the [journal cycle grant and
  service-role check](#거래-일지-복기-주기-hk-9276) before approving promotion.
  For `0028_chart_practice_channel`, complete the [channel practice grant and
  service-role check](#채널-연습-배포) before approving promotion.
  For `0029_chart_practice_liquidity_sweep`, complete the [liquidity sweep grant
  and service-role check](#유동성-스윕-연습-배포) before approving promotion.
  For `0031_trade_journal_plans`, complete the [journal plan grant and
  service-role check](#거래-일지-계획-배포) before approving promotion.
- Promotion: successful main push CI and successful main image publication
  each trigger `promote-deploy.yml`. Once both have succeeded for the same full
  SHA, the workflow reads the digest recorded by the successful publish
  attempt and verifies the OCI revision on the Linux amd64 and arm64 images.
  It compares the current `deploy` revision with the candidate using the
  deployed commit's approval policy.
- A hold leaves `deploy` in place. The Actions summary identifies the candidate
  SHA, both manifest digests and the reason for the hold. For bootstrap and
  later holds, record the decision and dispatch **Promote deploy tag** from
  `main` with those values and its `approval_ref`. An operator reviews the
  exact digest pair in the `factortrail-deploy-approval` GitHub environment.
  Promotion rechecks CI, image identity, main ancestry and the digest pair.
  If `deploy` has moved in the meantime, review the new range before dispatching
  again.

### One-time GitHub setup

A repository administrator sets the repository variable
`FACTORTRAIL_PROMOTION_CODE_SHA` to the full SHA of the operator-approved
main commit containing `deploy/promote_deploy.py`. Update the pin only when
approving a replacement helper. The candidate checkout supplies Git history
for range checks.

Configure the `factortrail-deploy-approval` environment for `main` with operator
reviewers, prevention of self-review and administrator bypass disabled. Then
set its environment secret `FACTORTRAIL_DEPLOY_APPROVAL_ENABLED` to `true`.
Without that secret, the manual approval job fails even if GitHub created an
environment with no protection rules. After setup, dispatch the first
published release with `deployed_digest=none` if the tag is still absent.

### Shiftgate container contract

| Setting | Contract |
| --- | --- |
| Image | `ghcr.io/mgh3326/factortrail:deploy` (Linux amd64 and arm64) |
| Command | Image default, `factortrail serve`, as a non-root user |
| Container port | TCP 8820. Set `FACTORTRAIL_ADDR=0.0.0.0:8820` for a probe outside the container. The service default binds to loopback. |
| Required environment | `FACTORTRAIL_PROFILE=retro` and all three `FACTORTRAIL_ACCESS_*` settings from [Configuration](#configuration). Set `FACTORTRAIL_PUBLIC_HOST` when the proxy forwards a public Host. |
| Upstream | Set both `FACTORTRAIL_RETRO_BASE_URL` and `FACTORTRAIL_RETRO_TOKEN_FILE` to serve live data. Mount the token read-only with permissions that let the container user read it. |
| Health probe | HTTP `GET /healthz` on port 8820 returns an empty `200` without credentials or upstream calls. `db` 모드에서는 데이터베이스 [읽기 점검](#get_bars-직접-읽기-autotrader_reads) 결과에 따라 빈 `200` 또는 `503`입니다. |

The host follows the tag with `shiftgate follow factortrail --tag deploy`.

## Provenance

`internal/auth/auth.go` adapts the JWKS parsing and the shape of the key cache
from `github.com/mgh3326/handoffkeep` at commit
`4f45717f5cf451dc5b6e535585164c073b0803f8`
(`internal/cfaccess/cfaccess.go`, MIT, Copyright (c) 2026 Kwanghyun Moon).
