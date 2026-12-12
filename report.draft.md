# 작업 메모 — hk 8720

목표: Factortrail의 분봉 DB 조회를 public 표로 옮기고, 최초 수신 이력이 값에 영향을 주는 읽기는 evidence 뷰를 사용해 기존 보드 payload를 유지한다.

데이터 모양: KR `(time, symbol, venue, session_date_kst, session_segment, OHLC/value, retrieved_at)`; US `(time, symbol, exchange, session_date, session_segment, OHLC/value, retrieved_at)`. KR/US evidence 뷰는 충돌한 봉의 최초 수신 OHLC/value를 투영한다. 읽기 흐름은 PostgreSQL → `boarddata` → board 화면/payload다. Toss 순위와 `kr_rsi_5m`는 이번 변경에서 제외한다.

Playbook: feature, thin end-to-end path. 사용한 절차: robin-mode, principle-foundational-thinking, principle-model-the-domain, principle-sequence-verifiable-units.

Acceptance (brief verbatim):
Tests: each changed query against fixture rows in the public shape; golden equality of board payloads before/after; a test asserting no Go file references research.kr_candles_1m / research.us_candles_1m / research.crypto_candles_1m.

진행:
- [x] public 조회 및 evidence 의미 테스트 작성; PostgreSQL fixture 실행은 CI 전용이며 로컬에서는 test DSN이 없어 skip
- [x] 실제 boarddata provider 결과와 고정 legacy payload golden 비교 테스트 추가; PostgreSQL 실행은 CI 전용
- [x] Go 파일 내 이전 분봉 표 참조 차단 테스트 통과; mutation probe에서 금지 참조 추가 시 실패 확인
- [x] 변경 패키지 테스트 통과
- [x] merge origin/main, commit/push, PR #76 생성
- [x] 첫 review round의 high 2건 및 medium 3건 수정
- [ ] finding disposition 댓글, 보고서 round 업로드

검증:
- `GOMAXPROCS=4 go test -p 2 -count=1 ./cmd/factortrail ./internal/board ./internal/collectionusage ./internal/providers/autotrader ./internal/providers/boarddata` — 다섯 패키지 모두 통과.
- `GOMAXPROCS=4 go test -p 2 -count=1 -run '^TestPublicMinuteQueriesUseFirstReceiptFixtureRows$' -v ./internal/providers/boarddata` — 로컬 test DSN 없음으로 DB test skip, 패키지 PASS.
- Mutation probe: 임시 Go 파일에 금지 참조 추가 후 `TestNoGoFileReferencesRetiredMinuteTables` FAIL; 임시 파일과 worktree 제거.
- `git diff --check` 통과. `git merge origin/main` 결과 `Already up to date`.
- PR: https://github.com/mgh3326/factortrail/pull/76; 수정 대상 reviewed head `e1ee16b42cc535cc0619cec82dd5e4c19341378e`.
- Review round 1: fixture INSERT에 명시적 열 목록과 `source` 값을 넣음; 실제 `Postgres.moverBars` 출력 JSON을 고정 legacy board payload golden과 비교; 정적 guard의 두 historical AT response fixture 예외를 명시하고 MCP table-name builder 테스트를 각 시장으로 확장.
- 수정 후 `GOMAXPROCS=4 go test -p 2 -count=1 ./cmd/factortrail ./internal/board ./internal/providers/boarddata` 통과. PostgreSQL test는 로컬 DSN 없이 CI 전용으로 skip.
- [ ] finding fix commit/push 및 dispositions; 보고서 round upload, READY

Noticed but not touched: `research.toss_*`, `research.kr_rsi_5m` 읽기; deploy/DB migration.
