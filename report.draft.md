# 작업 메모 — hk 8720

목표: Factortrail의 분봉 DB 조회를 public 표로 옮기고, 최초 수신 이력이 값에 영향을 주는 읽기는 evidence 뷰를 사용해 기존 보드 payload를 유지한다.

데이터 모양: KR `(time, symbol, venue, session_date_kst, session_segment, OHLC/value, retrieved_at)`; US `(time, symbol, exchange, session_date, session_segment, OHLC/value, retrieved_at)`. KR/US evidence 뷰는 충돌한 봉의 최초 수신 OHLC/value를 투영한다. 읽기 흐름은 PostgreSQL → `boarddata` → board 화면/payload다. Toss 순위와 `kr_rsi_5m`는 이번 변경에서 제외한다.

Playbook: feature, thin end-to-end path. 사용한 절차: robin-mode, principle-foundational-thinking, principle-model-the-domain, principle-sequence-verifiable-units.

Acceptance (brief verbatim):
Tests: each changed query against fixture rows in the public shape; golden equality of board payloads before/after; a test asserting no Go file references research.kr_candles_1m / research.us_candles_1m / research.crypto_candles_1m.

진행:
- [x] public 조회 및 evidence 의미 테스트 작성; PostgreSQL fixture 실행은 CI 전용이며 로컬에서는 test DSN이 없어 skip
- [x] board payload golden 동등성 테스트 통과
- [x] Go 파일 내 이전 분봉 표 참조 차단 테스트 통과; mutation probe에서 금지 참조 추가 시 실패 확인
- [x] 변경 패키지 테스트 통과
- [x] merge origin/main, commit/push, PR #76 생성
- [ ] 보고서 업로드, READY

검증:
- `GOMAXPROCS=4 go test -p 2 -count=1 ./cmd/factortrail ./internal/board ./internal/collectionusage ./internal/providers/autotrader ./internal/providers/boarddata` — 다섯 패키지 모두 통과.
- `GOMAXPROCS=4 go test -p 2 -count=1 -run '^TestPublicMinuteQueriesUseFirstReceiptFixtureRows$' -v ./internal/providers/boarddata` — 로컬 test DSN 없음으로 DB test skip, 패키지 PASS.
- Mutation probe: 임시 Go 파일에 금지 참조 추가 후 `TestNoGoFileReferencesRetiredMinuteTables` FAIL; 임시 파일과 worktree 제거.
- `git diff --check` 통과. `git merge origin/main` 결과 `Already up to date`.
- PR: https://github.com/mgh3326/factortrail/pull/76; 현재 PR head `9961cf796649d0da6de34f0baa4096dd139dff2b`.

Noticed but not touched: `research.toss_*`, `research.kr_rsi_5m` 읽기; deploy/DB migration.
