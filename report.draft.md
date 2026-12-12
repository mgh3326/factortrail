# 작업 메모 — hk 8720

목표: Factortrail의 분봉 DB 조회를 public 표로 옮기고, 최초 수신 이력이 값에 영향을 주는 읽기는 evidence 뷰를 사용해 기존 보드 payload를 유지한다.

데이터 모양: KR `(time, symbol, venue, session_date_kst, session_segment, OHLC/value, retrieved_at)`; US `(time, symbol, exchange, session_date, session_segment, OHLC/value, retrieved_at)`. KR/US evidence 뷰는 충돌한 봉의 최초 수신 OHLC/value를 투영한다. 읽기 흐름은 PostgreSQL → `boarddata` → board 화면/payload다. Toss 순위와 `kr_rsi_5m`는 이번 변경에서 제외한다.

Playbook: feature, thin end-to-end path. 사용한 절차: robin-mode, principle-foundational-thinking, principle-model-the-domain, principle-sequence-verifiable-units.

Acceptance (brief verbatim):
Tests: each changed query against fixture rows in the public shape; golden equality of board payloads before/after; a test asserting no Go file references research.kr_candles_1m / research.us_candles_1m / research.crypto_candles_1m.

진행:
- [ ] public 조회 및 evidence 의미 테스트
- [ ] board payload golden 동등성 테스트
- [ ] Go 파일 내 이전 분봉 표 참조 차단 테스트
- [ ] 변경 패키지 테스트
- [ ] merge origin/main, commit/push, PR, 보고서 업로드, READY

Noticed but not touched: `research.toss_*`, `research.kr_rsi_5m` 읽기; deploy/DB migration.
