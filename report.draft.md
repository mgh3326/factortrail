# Work notes — hk 8277 / 8282

Goal: add first-open/manual latest research context to symbol detail with per-part provenance/state, keep market-wide flows out of symbol evidence, and fix code/name search plus unsupported refresh behavior.

Data shape: AT response is four named `LatestContextPart`s (`news`, `disclosures`, `calendar_events`, `investor_flows`), each with status and item maps. Factortrail keeps one in-memory snapshot and one in-flight request per `{market,symbol}`; each item retains provider source/basis and gains a Factortrail first-received timestamp. A past-run cutoff determines whether its row is labeled as restored after cutoff.

Playbook: feature — thin end-to-end path, then edges. Acceptance is the closed list from the brief.

Initial inspection: assigned branch `wk/fthk8277-research-context`, clean at `f5e258d`; origin/main is the task base. AT #2952 exposes the required endpoint under the research-minutes machine-token gate. Search currently uses name substring; unsupported runless pages always render an active refresh button.

Verified unit: provider client uses `X-Research-Minutes-Ingest-Token`, 3-second timeout, bounded JSON read, and rejects mismatched market/symbol. Board cache is keyed by market+symbol, fresh for five minutes, and shares one flight; failed refresh retains the last snapshot and marks it stale. Detail fragments expose source, market/session, basis time, first receipt, per-part state labels, and cutoff restoration. Market-scope/daily ranking flows are filtered. Search exact-code routing precedes name matching; names match prefixes and aliases.

Checks run: `GOMAXPROCS=4 go test -p 2 ./internal/board ./internal/providers/autotrader` → pass; `git diff --check` → pass. No background processes started.
