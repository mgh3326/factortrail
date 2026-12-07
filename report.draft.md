# Work notes — hk 8542

Goal: the board shows the plan that belongs to each row. A row's own
`derived_level_plan` is rendered on the list and the detail (labelled 회차 후
생성 계획), a sell row never takes the buy plan, trigger and order price are
separate, and the status vocabulary is only 계획 유효 / 계획 만료 / 감시 대기.
Also: the upbit default run (no run id) failed while the pinned run link worked.

Data shape:
- provider `DerivedLevelPlan` gains `plan_id`, `batch_id`, `side`, `horizon`,
  `row_kind`, `trigger{kind,params}`, `order_price{method,lower,upper,params}`,
  `long_horizon{judgement,thesis_state,next_review_date}`,
  `held{decision,reason,quantity,take_profit,stop,thesis}`; `ScoringRunSummary`
  gains `venue`.
- board `planView` (plan_view.go) is built from the row's own plan by
  `attachPlan(row, board, runID)`: symbol, scoring_run_id, side and row_kind
  must match; a sell row takes only `side=reduce`, else `no_reduce_plan`.
- list and detail call the same `planView` template func.

Playbook: bug + feature. Red gate: the default upbit page renders only
"불러오는 중" on a cold cache (proved in a throwaway worktree at 638acc4; the
same test passes after the fix). Acceptance is the closed six-item list.

Phases: [x] contract sync to 58862d0 + lock; [x] provider types + decode tests;
[x] per-row plan attach + shared plan block; [x] detail derived + point-in-time;
[x] status vocabulary; [x] upbit cold-cache fallback; [x] acceptance tests;
[x] changed-package tests + vet + gofmt; [ ] report/PR/READY.

Checks: `GOMAXPROCS=4 go test -p 2 -count=1 ./internal/board/
./internal/providers/autotrader/` ok; `go vet ./...` clean; `gofmt -l .` empty.

Noticed but not touched: `account_type` is not a `DerivedLevelPlan` field (it is
`PlanRef.account_type` on `/plan-outcomes`), so 모의/실전 comes from `mock_only`;
the site nav label "주문·체결" belongs to the orders screen, so the status grep
runs over the board rows fragment and the detail's level-plan panel.
