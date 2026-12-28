# Factortrail

Factortrail (팩터트레일) is a Go service for investment data, analysis, and research, with traceable evidence and reproducible datasets.

투자 데이터의 출처와 분석 근거를 이어 주는 서비스.

## Status

P0 provides twelve read-only MCP tools backed by the `retro/v1` HTTP API of [auto_trader](https://github.com/mgh3326/auto_trader). Factortrail does not read a database directly and has no write or order path.

This build serves the `retro` profile with the twelve tools, behind Cloudflare Access authentication, through a client generated from a pinned copy of the auto_trader contract. See [docs/service.md](docs/service.md).

The `board` profile shows stored candidate-scoring runs, boards and symbol
evidence from auto_trader. It uses Go templates and vendored htmx and runs as
a separate Factortrail process behind Cloudflare Access. See the
[board service settings](docs/service.md#candidate-scoring-board).

Later capabilities may own data quality, datasets, and analysis when their value, source of truth, validation, migration, and rollback are established.

## Observability

Logs are JSON on standard output. Optional Prometheus metrics (`FACTORTRAIL_METRICS_ADDR`, loopback only) and Sentry error reporting (`FACTORTRAIL_SENTRY_DSN`, off when unset) are described in [docs/service.md](docs/service.md#observability). Reports and metrics never carry a token, header, cookie, query string, email address or JWT. Creating the Sentry project and DSN, the NCP scrape setup and log collection are outside this repository's scope.

## Chart predictions

`chart_prediction_record`와 `chart_prediction_scores`는 UPBIT·BINANCE 외에 `KRX:005930`, `KRX:0167A0`, `NASDAQ:NVDA`, `NYSE:KO`, `AMEX:SPY` 같은 주식 일봉도 지원합니다. 주식은 `tf=1d`와 거래일의 UTC 자정(예: `2026-12-29T00:00:00Z`)을 사용합니다. 라이브 예측은 정규장 마감 전에 기록해야 합니다. 국내 일봉은 한국 시각 20시부터, 미국 일봉은 정규장 마감부터 저장된 봉으로 채점합니다.

`factortrail migrate` builds the Factortrail-owned `factortrail` schema, and `FACTORTRAIL_PREDICTIONS_POSTGRES_DSN` turns on the `chart_prediction_record`, `chart_prediction_list`, `chart_prediction_scores`, `chart_bars_until`, `chart_structure_until` and `chart_annotations` tools on the retro profile and the prediction markers and scoring panel on the board's 1h symbol chart; without it they are not registered and the chart shows no predictions. See [docs/service.md](docs/service.md#chart-predictions). The same DSN turns on the `trade_plan_record`, `trade_plan_list` and `trade_plan_scores` tools and the board's `/plans` page (virtual trade plans scored by author; see [docs/service.md](docs/service.md#trade-plans)). 같은 DSN으로 [Pickle 브래킷 계획·승인과 fillwire 조회 API](docs/bracket-plans.md)를 구성할 수 있습니다.

The same DSN also turns on the `chart_line_save`, `chart_line_list` and `chart_line_retire` tools and the board's click-to-draw lines (horizontal, trend, channel; saved, judged against closed bars, retired) on the upbit and binance charts.

## Data policy

This repository is public. It holds code and fully synthetic test data only. Real account, amount, or holdings data, including anonymized copies, never enters this repository.

## License

MIT
