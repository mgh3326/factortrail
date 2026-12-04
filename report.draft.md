# Work notes — hk 8382

Goal: add a read-only `수집 상태` tab to the Factortrail board using AT's `GET /trading/api/collection-status`; preserve unobserved consumer usage as `미확인`, and record Factortrail board/MCP reads locally because AT offers no hit-write API.

Data shape: one typed AT snapshot (`as_of`, `collectors[]`, each with verdict, tables/freshness/counts, per-kind `last_use`, optional on-demand stats, and nullable `run_count`) plus Factortrail hit counters keyed by `{kind, collection/table}`. They remain in memory by default and can use a shared Redis URL across board/MCP profiles; the board tab overlays those last-hit timestamps on the AT snapshot. Null scheduler observations and missing freshness/consumer data remain distinct states.

Playbook: feature — thin end-to-end path, then edges. Acceptance is the closed two-item list from the brief.

Design alternatives considered: (1) display the AT response directly and rely on its markers; rejected because no usage-write endpoint exists, so Factortrail reads would stay unobserved. (2) record `{kind, collection, time, count}` hits at Factortrail read paths, optionally share them through Redis, and merge their latest timestamps into the response for rendering; selected because it preserves the API's other collector evidence and does not modify AT collection behavior.

Grounding: AT `main` contains the hk 8381 route and documents the auth header as `X-Collection-Status-Token`, the disabled-by-default/401/403 gate, and the response fields. Registry says board scoring reads `review.candidate_scoring_runs`; board bars read `research.kr_candles_1m` / `research.us_candles_1m`; MCP retro bars read public daily candle tables and minute reads use the same research candle tables.

Checks: `GOMAXPROCS=4 go test -p 2 ./cmd/factortrail ./internal/board ./internal/config ./internal/mcp ./internal/providers/autotrader ./internal/collectionusage` → all six packages passed. `git diff --check origin/main...HEAD` → pass. No database or background service was started.

Phases: [x] AT typed client/config; [x] tab rendering and status labels; [x] board/MCP hit accounting; [x] changed-package checks; [ ] PR/report/READY.
